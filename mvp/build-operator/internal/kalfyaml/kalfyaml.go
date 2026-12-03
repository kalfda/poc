// Package kalfyaml parses a function's kalf.yaml (the simple
// key: value + comma-list schema the runtimes write).
//
// The operator's parse is observation + validation only - never
// interpretation (that is /bin/materialize's business).
package kalfyaml

import (
	"fmt"
	"strings"
)

// KalfYaml is the observed content of a function's kalf.yaml.
type KalfYaml struct {
	APIVersion string
	Runtime    string
	Extensions []string
	Interface  string
	EventTypes []string
}

// Parse parses kalf.yaml content.
func Parse(data string) (*KalfYaml, error) {
	k := &KalfYaml{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("unparseable line %q", line)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch key {
		case "apiVersion":
			k.APIVersion = value
		case "runtime":
			k.Runtime = value
		case "interface":
			k.Interface = value
		case "extensions":
			k.Extensions = parseCSV(value)
		case "eventtypes":
			k.EventTypes = parseCSV(value)
		case "eventtype": // single-eventtype fallback
			if value != "" {
				k.EventTypes = []string{value}
			}
		default:
			// unknown fields within a supported version are ignored
		}
	}
	if k.Runtime == "" {
		return nil, fmt.Errorf("no runtime declared")
	}
	return k, nil
}

func parseCSV(s string) []string {
	var out []string
	for _, e := range strings.Split(s, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}
