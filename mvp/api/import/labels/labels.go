// Package labels defines the kalfda OCI label schema and its parsing.
//
// The labels on a toolkit image (Runtime) or data image (Extension) are
// the single authoritative home of the facts the corresponding CR
// carries. This prototype's importer reads them via `podman image
// inspect`; the future importer controller reads the same labels via a
// registry manifest fetch. The schema is identical either way.
package labels

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Prefix is the label namespace for all kalfda facts.
const Prefix = "app.kalfda.org/"

// Kinds of labeled images.
const (
	KindRuntime   = "runtime"
	KindExtension = "extension"
)

// Input is one named image input of a runtime (e.g. toolkit, base).
type Input struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
}

// Mode is an invocation-mode support claim.
type Mode struct {
	Name   string `json:"name"`
	Native string `json:"native,omitempty"` // suite version when native; empty = adapter
}

// RequiredConfig is one declared config key.
type RequiredConfig struct {
	Name        string `json:"name"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
}

// Facts is the parsed, validated label set of a kalfda image.
type Facts struct {
	Kind     string // runtime | extension
	Name     string // family name, e.g. "go"
	Stream   string // stream, e.g. "2.1"
	Default  bool
	Language string

	// Runtime-only:
	Inputs               []Input
	ContainerfilePath    string
	EventTypes           []string
	Interfaces           []string
	Modes                []Mode
	KalfYamlSchemas      []string
	FragmentSchema       string
	RequiredConfig       []RequiredConfig

	// Extension-only:
	Runtimes []string // reference syntax: "go", "go:2.1"

	// ImageRef is the ref the labels were read from; used as the
	// default toolkit input for runtimes and as the Extension image.
	ImageRef string
}

// familyNameRule rejects family names ending in -<digits>: they collide
// with the stream mangling (go-2 family + stream 1 would produce
// the CR name of go:2-1). See the plan's naming rule.
var familyNameRule = regexp.MustCompile(`-\d+$`)

// CRName returns the deterministic CR name for the reference
// "name:stream" (':' and '.' map to '-'): go:2.1 -> go-2-1.
func CRName(name, stream string) string {
	r := strings.NewReplacer(":", "-", ".", "-")
	return r.Replace(name + ":" + stream)
}

// Parse validates and decodes a raw label map.
func Parse(raw map[string]string, imageRef string) (*Facts, error) {
	f := &Facts{ImageRef: imageRef}

	f.Kind = raw[Prefix+"type"]
	if f.Kind != KindRuntime && f.Kind != KindExtension {
		return nil, fmt.Errorf("label %s must be %q or %q (got %q)",
			Prefix+"type", KindRuntime, KindExtension, f.Kind)
	}

	f.Name = raw[Prefix+"name"]
	if f.Name == "" {
		return nil, fmt.Errorf("missing required label %sname", Prefix)
	}
	if !isValidDNSName(f.Name) {
		return nil, fmt.Errorf("runtime/extension name %q is not a valid DNS label", f.Name)
	}
	if familyNameRule.MatchString(f.Name) {
		return nil, fmt.Errorf("name %q ends in -<digits>; such names collide with "+
			"the stream name mangling (see the plan's naming rule)", f.Name)
	}

	f.Stream = raw[Prefix+"stream"]
	if f.Stream == "" {
		return nil, fmt.Errorf("missing required label %sstream", Prefix)
	}
	for _, ch := range f.Stream {
		if !(ch == '.' || ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z') {
			return nil, fmt.Errorf("stream %q may only contain [a-zA-Z0-9.]", f.Stream)
		}
	}

	f.Default = raw[Prefix+"default"] == "true"
	f.Language = raw[Prefix+"language"]

	var err error
	if f.EventTypes, err = csvLabel(raw, "eventtypes"); err != nil {
		return nil, err
	}
	if f.RequiredConfig, err = requiredConfigLabel(raw); err != nil {
		return nil, err
	}
	f.FragmentSchema = raw[Prefix+"fragment-schema-version"]

	switch f.Kind {
	case KindRuntime:
		if f.ContainerfilePath = raw[Prefix+"containerfile"]; f.ContainerfilePath == "" {
			f.ContainerfilePath = "/opt/kalfda/Containerfile"
		}
		if f.Interfaces, err = csvLabel(raw, "interfaces"); err != nil {
			return nil, err
		}
		if len(f.Interfaces) == 0 {
			f.Interfaces = []string{"typed", "cloudevents", "http"}
		}
		if f.Modes, err = modesLabel(raw); err != nil {
			return nil, err
		}
		if f.KalfYamlSchemas, err = csvLabel(raw, "kalf-yaml-schema-versions"); err != nil {
			return nil, err
		}
		if len(f.KalfYamlSchemas) == 0 {
			f.KalfYamlSchemas = []string{"kalfda.org/function/v1alpha1"}
		}
		f.Inputs, err = inputsLabel(raw, imageRef)
	case KindExtension:
		if f.Runtimes, err = csvLabel(raw, "runtimes"); err != nil {
			return nil, err
		}
		if len(f.Runtimes) == 0 {
			return nil, fmt.Errorf("extension %q must declare %sruntimes", f.Name, Prefix)
		}
		for _, r := range f.Runtimes {
			if err := validateRef(r); err != nil {
				return nil, err
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

// inputsLabel decodes the inputs JSON label. When absent, the runtime
// gets a single toolkit input pointing at the labeled image itself.
func inputsLabel(raw map[string]string, imageRef string) ([]Input, error) {
	v := raw[Prefix+"inputs"]
	if v == "" {
		return []Input{{Name: "toolkit", Ref: imageRef}}, nil
	}
	m := map[string]string{}
	if err := json.Unmarshal([]byte(v), &m); err != nil {
		return nil, fmt.Errorf("label %sinputs: %v", Prefix, err)
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("label %sinputs: empty", Prefix)
	}
	var out []Input
	for name, ref := range m {
		if !isValidArgName(name) {
			return nil, fmt.Errorf("input name %q must be a valid Containerfile ARG identifier ([a-zA-Z_][a-zA-Z0-9_]*)", name)
		}
		out = append(out, Input{Name: name, Ref: ref})
	}
	// deterministic order
	sortInputs(out)
	return out, nil
}

func modesLabel(raw map[string]string) ([]Mode, error) {
	v := raw[Prefix+"modes"]
	if v == "" {
		return nil, nil
	}
	var out []Mode
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, fmt.Errorf("label %smodes: %v", Prefix, err)
	}
	return out, nil
}

func requiredConfigLabel(raw map[string]string) ([]RequiredConfig, error) {
	v := raw[Prefix+"required-config"]
	if v == "" {
		return nil, nil
	}
	var out []RequiredConfig
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, fmt.Errorf("label %srequired-config: %v", Prefix, err)
	}
	return out, nil
}

func csvLabel(raw map[string]string, name string) ([]string, error) {
	v := strings.TrimSpace(raw[Prefix+name])
	if v == "" {
		return nil, nil
	}
	var out []string
	for _, item := range strings.Split(v, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, fmt.Errorf("label %s%s: empty item", Prefix, name)
		}
		out = append(out, item)
	}
	return out, nil
}

// validateRef checks the name[:stream] reference syntax.
func validateRef(r string) error {
	parts := strings.SplitN(r, ":", 2)
	if !isValidDNSName(parts[0]) {
		return fmt.Errorf("invalid runtime reference %q", r)
	}
	if len(parts) == 2 && parts[1] == "" {
		return fmt.Errorf("invalid runtime reference %q (empty stream)", r)
	}
	return nil
}

func isValidDNSName(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i, ch := range s {
		ok := ch == '-' || ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z'
		if i == 0 && !(ch >= 'a' && ch <= 'z') {
			return false
		}
		if !ok {
			return false
		}
	}
	return !strings.HasSuffix(s, "-")
}

func isValidArgName(s string) bool {
	if s == "" {
		return false
	}
	for i, ch := range s {
		ok := ch == '_' || ch >= '0' && ch <= '9' && i > 0 ||
			ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z'
		if !ok {
			return false
		}
	}
	return true
}

func sortInputs(in []Input) {
	for i := 1; i < len(in); i++ {
		for j := i; j > 0 && in[j].Name < in[j-1].Name; j-- {
			in[j], in[j-1] = in[j-1], in[j]
		}
	}
}
