package dependencies

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	token = regexp.MustCompile(`^[A-Za-z0-9._+:-]+$`)
	holes = map[bool]string{true: `[A-Za-z0-9._+:-]+`, false: `[^\s"']+`}
)

type pin struct {
	pattern  *regexp.Regexp
	rendered string
}

func (e Entry) pin(template string) (pin, error) {
	var pattern, rendered strings.Builder
	last, fields := 0, 0
	for _, match := range placeholder.FindAllStringSubmatchIndex(template, -1) {
		name := template[match[2]:match[3]]
		if !e.has(name) {
			continue
		}
		value, err := e.Value(name)
		if err != nil {
			return pin{}, err
		}
		pattern.WriteString(regexp.QuoteMeta(template[last:match[0]]))
		pattern.WriteString(holes[token.MatchString(value)])
		rendered.WriteString(template[last:match[0]])
		rendered.WriteString(value)
		last = match[1]
		fields++
	}
	if fields == 0 {
		return pin{}, fmt.Errorf("pin %q names no field", template)
	}
	pattern.WriteString(regexp.QuoteMeta(template[last:]))
	rendered.WriteString(template[last:])
	compiled, err := regexp.Compile(pattern.String())
	if err != nil {
		return pin{}, err
	}
	return pin{pattern: compiled, rendered: rendered.String()}, nil
}

func (p pin) apply(content []byte) ([]byte, int) {
	matches := 0
	updated := p.pattern.ReplaceAllFunc(content, func([]byte) []byte {
		matches++
		return []byte(p.rendered)
	})
	return updated, matches
}
