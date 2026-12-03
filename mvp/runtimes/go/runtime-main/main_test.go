package main

import (
	"os"
	"strings"
	"testing"
)

const awsTemplatePath = "../../extensions/aws/image/eventtypes/com.amazonaws.s3.ObjectCreated.yaml"

func TestParseEventTypeTemplate(t *testing.T) {
	tpl, err := parseEventTypeTemplate(awsTemplatePath)
	if err != nil {
		t.Fatal(err)
	}
	if tpl.apiVersion != "kalfda.org/eventtype/v1alpha1" {
		t.Errorf("apiVersion = %q", tpl.apiVersion)
	}
	if tpl.eventtype != "com.amazonaws.s3.ObjectCreated" {
		t.Errorf("eventtype = %q", tpl.eventtype)
	}
	for _, want := range []string{"encoding/json", "kalfda.example/aws"} {
		if !contains(tpl.imports, want) {
			t.Errorf("imports missing %q: %v", want, tpl.imports)
		}
	}
	if !strings.Contains(tpl.adapter, `"com.amazonaws.s3.ObjectCreated": func(ctx context.Context, ev event.Event)`) {
		t.Errorf("adapter block wrong:\n%s", tpl.adapter)
	}
	if !strings.Contains(tpl.handlerStub, "func onS3ObjectCreated(ctx context.Context, s3Event aws.S3Event) error") {
		t.Errorf("handlerStub block wrong:\n%s", tpl.handlerStub)
	}
	if !strings.Contains(tpl.testStub, "func TestOnS3ObjectCreated") {
		t.Errorf("testStub block wrong:\n%s", tpl.testStub)
	}
}

func TestParseEventTypeTemplateSkew(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/com.example.Broken.yaml"
	bad := "apiVersion: kalfda.org/eventtype/v9beta9\neventtype: com.example.Broken\n"
	if err := writeFile(path, bad); err != nil {
		t.Fatal(err)
	}
	_, err := parseEventTypeTemplate(path)
	if err == nil || !strings.Contains(err.Error(), "not supported by this runtime") {
		t.Fatalf("expected skew error, got %v", err)
	}
}

func TestLoadEventTypeTemplates(t *testing.T) {
	// staged root: two extensions, the second overriding the shared eventtype
	root := t.TempDir()
	tpl := func(eventtype, marker string) string {
		return "apiVersion: kalfda.org/eventtype/v1alpha1\n" +
			"eventtype: " + eventtype + "\n" +
			"adapter: |\n    \"" + eventtype + "\": " + marker + "\n"
	}
	for _, d := range []string{"1-one", "2-two"} {
		if err := mkdir(root + "/" + d + "/eventtypes"); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeFile(root+"/1-one/eventtypes/com.example.A.yaml", tpl("com.example.A", "one")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(root+"/1-one/eventtypes/com.example.Shared.yaml", tpl("com.example.Shared", "one")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(root+"/2-two/eventtypes/com.example.Shared.yaml", tpl("com.example.Shared", "two")); err != nil {
		t.Fatal(err)
	}

	templates, err := loadEventTypeTemplates(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(templates) != 2 {
		t.Fatalf("expected 2 templates, got %d", len(templates))
	}
	// last wins on collision (kalf.yaml extension order)
	if !strings.Contains(templates["com.example.Shared"].adapter, "two") {
		t.Errorf("collision not resolved last-wins: %v", templates["com.example.Shared"].adapter)
	}
	// a missing root is not an error (no extensions staged)
	if m, err := loadEventTypeTemplates(root + "/does-not-exist"); err != nil || len(m) != 0 {
		t.Errorf("missing root should be empty, got %v, %v", m, err)
	}
}

func TestAssembleDispatchMixed(t *testing.T) {
	templates := map[string]eventTypeTemplate{
		"com.example.Typed": {adapter: "\"com.example.Typed\": typedAdapter,\n", imports: []string{"encoding/json"}},
	}
	dispatch, imports := assembleDispatch([]string{"com.acme.Plain", "com.example.Typed"}, templates)
	if !strings.Contains(dispatch, "\"com.acme.Plain\": onPlain,") {
		t.Errorf("default dispatch entry missing:\n%s", dispatch)
	}
	if !strings.Contains(dispatch, "\"com.example.Typed\": typedAdapter,") {
		t.Errorf("template dispatch entry missing:\n%s", dispatch)
	}
	if !contains(imports, "encoding/json") {
		t.Errorf("template imports not collected: %v", imports)
	}
}

func TestMethodName(t *testing.T) {
	cases := map[string]string{
		"com.acme.OrderShipped":          "onOrderShipped",
		"com.amazonaws.s3.ObjectCreated": "onObjectCreated",
		"http":                           "onHttp",
	}
	for in, want := range cases {
		if got := methodName(in); got != want {
			t.Errorf("methodName(%q) = %q, want %q", in, got, want)
		}
	}
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// tiny fs helpers (kept local so the runtime stays dependency-free)
func writeFile(path, content string) error { return os.WriteFile(path, []byte(content), 0o644) }
func mkdir(path string) error              { return os.MkdirAll(path, 0o755) }
