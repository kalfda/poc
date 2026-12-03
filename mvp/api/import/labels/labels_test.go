package labels

import "testing"

func TestCRName(t *testing.T) {
	cases := map[[2]string]string{
		{"go", "2.1"}:   "go-2-1",
		{"quarkus-maven", "1"}: "quarkus-maven-1",
		{"aws", "1.0"}:         "aws-1-0",
	}
	for in, want := range cases {
		if got := CRName(in[0], in[1]); got != want {
			t.Errorf("CRName(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestParseRuntimeMinimal(t *testing.T) {
	f, err := Parse(map[string]string{
		Prefix + "type":   "runtime",
		Prefix + "name":   "go",
		Prefix + "stream": "2.1",
	}, "localhost/kalfda-runtime-go:2.1")
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind != KindRuntime || f.Name != "go" || f.Stream != "2.1" {
		t.Fatalf("bad facts: %+v", f)
	}
	// toolkit input defaults to the inspected image
	if len(f.Inputs) != 1 || f.Inputs[0].Name != "toolkit" ||
		f.Inputs[0].Ref != "localhost/kalfda-runtime-go:2.1" {
		t.Fatalf("default toolkit input wrong: %+v", f.Inputs)
	}
	if f.ContainerfilePath != "/opt/kalfda/Containerfile" {
		t.Errorf("containerfile default wrong: %q", f.ContainerfilePath)
	}
	if len(f.KalfYamlSchemas) != 1 || f.KalfYamlSchemas[0] != "kalfda.org/function/v1alpha1" {
		t.Errorf("kalf.yaml schema default wrong: %v", f.KalfYamlSchemas)
	}
}

func TestParseExtension(t *testing.T) {
	f, err := Parse(map[string]string{
		Prefix + "type":              "extension",
		Prefix + "name":              "aws",
		Prefix + "stream":            "1.0",
		Prefix + "runtimes":          "quarkus-maven, go:2.1",
		Prefix + "eventtypes":        "com.amazonaws.s3.ObjectCreated,com.amazonaws.s3.ObjectDeleted",
		Prefix + "fragment-schema-version": "kalfda.org/dependencies/v1alpha1",
	}, "localhost/kalfda-ext-aws:1.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Runtimes) != 2 || f.Runtimes[0] != "quarkus-maven" || f.Runtimes[1] != "go:2.1" {
		t.Fatalf("runtimes wrong: %v", f.Runtimes)
	}
	if len(f.EventTypes) != 2 {
		t.Fatalf("eventtypes wrong: %v", f.EventTypes)
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name  string
		raw   map[string]string
		match string
	}{
		{"missing type", map[string]string{}, "type"},
		{"missing name", map[string]string{Prefix + "type": "runtime", Prefix + "stream": "1"}, "name"},
		{"missing stream", map[string]string{Prefix + "type": "runtime", Prefix + "name": "x"}, "stream"},
		{
			"family ends in digits",
			map[string]string{Prefix + "type": "runtime", Prefix + "name": "go-2", Prefix + "stream": "1"},
			"collide",
		},
		{
			"bad family name",
			map[string]string{Prefix + "type": "runtime", Prefix + "name": "Vendor_Go", Prefix + "stream": "1"},
			"DNS",
		},
		{
			"bad stream chars",
			map[string]string{Prefix + "type": "runtime", Prefix + "name": "go", Prefix + "stream": "2/x"},
			"stream",
		},
		{
			"extension without runtimes",
			map[string]string{Prefix + "type": "extension", Prefix + "name": "aws", Prefix + "stream": "1"},
			"runtimes",
		},
		{
			"bad input arg name",
			map[string]string{
				Prefix + "type": "runtime", Prefix + "name": "go", Prefix + "stream": "1",
				Prefix + "inputs": `{"lib-messaging":"ref"}`,
			},
			"ARG",
		},
		{
			"bad inputs json",
			map[string]string{
				Prefix + "type": "runtime", Prefix + "name": "go", Prefix + "stream": "1",
				Prefix + "inputs": `{`,
			},
			"inputs",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse(c.raw, "img")
			if err == nil {
				t.Fatalf("expected error containing %q, got none", c.match)
			}
			if !contains(err.Error(), c.match) {
				t.Fatalf("error %q does not contain %q", err, c.match)
			}
		})
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
