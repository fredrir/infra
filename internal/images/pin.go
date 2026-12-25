package images

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Pinned is what a run of Pin wrote.
type Pinned struct {
	// References are the images that moved, each as name@digest.
	References []string
	// Paths are the files that changed, relative to the repository.
	Paths []string
}

// Generate produces what follows from the pinned files and is written by a
// tool. It returns the repository paths it changed.
type Generate func(ctx context.Context, root string) ([]string, error)

var digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// Pin moves the tracked files that name a catalog image by digest to the
// digest the registry holds under the tag of that image for HEAD, and then
// runs generate when a file changed. An image whose tag is not in the
// registry has not been built from these inputs and keeps the digest it has.
//
// An image also keeps its digest when a file naming it is one of its own
// build inputs, directly or by way of another image. Writing the new digest
// there would give the image another tag, another build and another digest,
// and the next run would start over.
func (p Planner) Pin(ctx context.Context, catalog string, generate Generate) (Pinned, error) {
	entries, err := p.tagged(ctx, catalog)
	if err != nil {
		return Pinned{}, err
	}
	if len(entries) == 0 {
		return Pinned{}, nil
	}
	names := make([]string, len(entries))
	for index, entry := range entries {
		names[index] = regexp.QuoteMeta(entry.Image)
	}
	reference := regexp.MustCompile(`(` + strings.Join(names, "|") + `)@(sha256:[a-f0-9]{64})`)
	paths, err := p.naming(ctx, entries)
	if err != nil {
		return Pinned{}, err
	}
	contents := map[string][]byte{}
	named := map[string][]string{}
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(p.Root, path))
		if err != nil {
			return Pinned{}, err
		}
		contents[path] = data
		for _, match := range reference.FindAllSubmatch(data, -1) {
			if image := string(match[1]); !slices.Contains(named[image], path) {
				named[image] = append(named[image], path)
			}
		}
	}
	digests := map[string]string{}
	for _, entry := range entries {
		if len(named[entry.Image]) == 0 {
			continue
		}
		if path := rebuilds(entries, named, entry.Image); path != "" {
			fmt.Fprintf(p.Log, "Left as it is: %s, because %s names it and is among the inputs it is built from\n", entry.Image, path)
			continue
		}
		status, digest, err := p.manifest(ctx, entry)
		switch {
		case err != nil:
			return Pinned{}, err
		case status == http.StatusNotFound:
			fmt.Fprintf(p.Log, "Not built: %s:%s\n", entry.Image, entry.Tag)
		case status != http.StatusOK || !digestPattern.MatchString(digest):
			return Pinned{}, fmt.Errorf("registry answered %d with digest %q for %s:%s", status, digest, entry.Image, entry.Tag)
		default:
			digests[entry.Image] = digest
		}
	}
	var pinned Pinned
	for _, path := range paths {
		moved := reference.ReplaceAllFunc(contents[path], func(found []byte) []byte {
			image, _, _ := strings.Cut(string(found), "@")
			current, ok := digests[image]
			if !ok || image+"@"+current == string(found) {
				return found
			}
			if !slices.Contains(pinned.References, image+"@"+current) {
				pinned.References = append(pinned.References, image+"@"+current)
			}
			return []byte(image + "@" + current)
		})
		if bytes.Equal(moved, contents[path]) {
			continue
		}
		info, err := os.Stat(filepath.Join(p.Root, path))
		if err != nil {
			return Pinned{}, err
		}
		if err := os.WriteFile(filepath.Join(p.Root, path), moved, info.Mode().Perm()); err != nil {
			return Pinned{}, err
		}
		pinned.Paths = append(pinned.Paths, path)
	}
	slices.Sort(pinned.References)
	for _, entry := range entries {
		if digest, ok := digests[entry.Image]; ok && !slices.Contains(pinned.References, entry.Image+"@"+digest) {
			fmt.Fprintln(p.Log, "Unchanged:", entry.Image)
		}
	}
	for _, moved := range pinned.References {
		fmt.Fprintln(p.Log, "Pinned:", moved)
	}
	if len(pinned.Paths) != 0 && generate != nil {
		generated, err := generate(ctx, p.Root)
		if err != nil {
			return Pinned{}, err
		}
		for _, path := range generated {
			if !slices.Contains(pinned.Paths, path) {
				pinned.Paths = append(pinned.Paths, path)
			}
		}
	}
	return pinned, nil
}

// naming lists the tracked regular files that name a catalog image by
// digest. Test sources and test data hold digests of their own making, and an
// encrypted file no longer verifies after an edit, so those are left out.
func (p Planner) naming(ctx context.Context, entries []Image) ([]string, error) {
	arguments := []string{"grep", "-z", "--files-with-matches", "-I", "--fixed-strings"}
	for _, entry := range entries {
		arguments = append(arguments, "-e", entry.Image+"@sha256:")
	}
	command := exec.CommandContext(ctx, "git", arguments...)
	command.Dir = p.Root
	output, err := command.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("search the tracked files: %w", err)
	}
	var paths []string
	for _, path := range strings.Split(strings.TrimSuffix(string(output), "\x00"), "\x00") {
		if strings.HasSuffix(path, "_test.go") || strings.Contains("/"+path, "/testdata/") || strings.HasSuffix(path, ".sops.yaml") {
			continue
		}
		if info, err := os.Lstat(filepath.Join(p.Root, path)); err == nil && info.Mode().IsRegular() {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// rebuilds returns a file that names the image by digest and is a build input
// of that image, directly or by way of the images in between. It returns ""
// when a new digest for the image leaves its own tag alone.
func rebuilds(entries []Image, named map[string][]string, image string) string {
	visited := map[string]bool{}
	var walk func(from string) string
	walk = func(from string) string {
		for _, next := range entries {
			index := slices.IndexFunc(named[from], next.feeds)
			if index < 0 {
				continue
			}
			if next.Image == image {
				return named[from][index]
			}
			if !visited[next.Image] {
				visited[next.Image] = true
				if walk(next.Image) != "" {
					return named[from][index]
				}
			}
		}
		return ""
	}
	return walk(image)
}

// Follow pins the newest main and pushes the result there as one commit. A
// push that main has moved away from starts over from the new main, so what
// is pushed was computed for the commit it lands on. When there is nothing to
// write, no commit is made.
//
// The checkout is moved to the fetched commit, which is why it starts from
// one without changes of its own.
func (p Planner) Follow(ctx context.Context, catalog string, generate Generate) (Pinned, error) {
	status, err := p.git(ctx, "status", "--porcelain")
	if err != nil {
		return Pinned{}, err
	}
	if status != "" {
		return Pinned{}, errors.New("the checkout has changes of its own, and pushing pins moves it to the newest main")
	}
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := p.git(ctx, "-c", "credential.helper=!gh auth git-credential", "fetch", "--quiet", "origin", "main"); err != nil {
			return Pinned{}, err
		}
		if _, err := p.git(ctx, "checkout", "--quiet", "--detach", "FETCH_HEAD"); err != nil {
			return Pinned{}, err
		}
		pinned, err := p.Pin(ctx, catalog, generate)
		if err != nil {
			return Pinned{}, err
		}
		if _, err := p.git(ctx, "add", "--all"); err != nil {
			return Pinned{}, err
		}
		if staged, err := p.git(ctx, "diff", "--cached", "--name-only"); err != nil {
			return Pinned{}, err
		} else if staged == "" {
			fmt.Fprintln(p.Log, "Nothing to pin")
			return Pinned{}, nil
		}
		if _, err := p.git(ctx, "-c", "user.name=infra-release", "-c", "user.email=infra-release@users.noreply.github.com", "commit", "--quiet", "-m", "Pin rebuilt images", "-m", strings.Join(pinned.References, "\n")); err != nil {
			return Pinned{}, err
		}
		if _, err := p.git(ctx, "-c", "credential.helper=!gh auth git-credential", "push", "--quiet", "origin", "HEAD:main"); err == nil {
			return pinned, nil
		}
		fmt.Fprintln(p.Log, "The push was not accepted; starting over from the newest main")
	}
	return Pinned{}, errors.New("pushing the pins to main failed three times")
}

func (p Planner) git(ctx context.Context, arguments ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", arguments...)
	command.Dir = p.Root
	command.Stderr = p.Log
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(arguments, " "), err)
	}
	return strings.TrimSpace(string(output)), nil
}
