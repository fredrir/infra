package dependencies

import (
	"fmt"
	"go/format"
	"maps"
	"slices"
	"strings"
)

const ToolAssets = "internal/ci/toolassets.go"

func writeTools(files *tree, catalog Catalog) error {
	if len(catalog[Tools]) == 0 {
		return nil
	}
	type asset struct{ url, digest, member string }
	assets := map[string]asset{}
	for _, id := range slices.Sorted(maps.Keys(catalog[Tools])) {
		entry := catalog[Tools][id]
		url, _ := entry.Value("url")
		digest, _ := entry.Value("sha256")
		for binary, member := range entry.Binaries {
			if _, taken := assets[binary]; taken {
				return fmt.Errorf("%s.%s: binary %s is declared twice", Tools, id, binary)
			}
			resolved := placeholder.ReplaceAllStringFunc(member, func(match string) string {
				if value, err := entry.Value(match[1 : len(match)-1]); err == nil {
					return value
				}
				return match
			})
			assets[binary] = asset{url, digest, resolved}
		}
	}
	var source strings.Builder
	source.WriteString("package ci\n\nvar ToolAssets = map[string]ToolAsset{\n")
	for _, binary := range slices.Sorted(maps.Keys(assets)) {
		fmt.Fprintf(&source, "%q: {URL: %q, Digest: %q, Member: %q},\n", binary, assets[binary].url, assets[binary].digest, assets[binary].member)
	}
	source.WriteString("}\n")
	formatted, err := format.Source([]byte(source.String()))
	if err != nil {
		return err
	}
	files.write(ToolAssets, formatted)
	return nil
}
