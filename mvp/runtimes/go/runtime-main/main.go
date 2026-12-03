// The go runtime's binaries. One source builds the entry points:
//
//	/bin/materialize - materialize mode: generate boilerplate into an
//	                existing function source tree (kalf.yaml must exist)
//	/bin/create      - create mode: initialize a new function directory
//	                (kalf.yaml + handler.go + handler_test.go) - user-owned
//	                files ONLY, written exactly once, never overwritten
//
// (/bin/test is a plain script, test.sh - it only needs `go test`.)
//
// All are compiled from this source; the mode is selected via argv[0]
// (or an explicit "create" first argument).
//
// MVP hardening over the PoC (see mvp/runtimes/PLAN.md):
//   - kalf.yaml carries an apiVersion, skew-checked here (hard-fail on
//     newer, unknown fields within a supported version ignored)
//   - eventtypes is a list: one handler method per eventtype,
//     dispatched on the CloudEvents type (the "typed" interface)
//   - eventtype templates (schema kalfda.org/eventtype/v1alpha1):
//     extensions may carry a per-eventtype template making the handler
//     *payload-typed* - the template's adapter block is rendered into
//     the generated dispatch (bridging the runtime's envelope handler
//     to the typed handler) and its handlerStub into handler.go at
//     create time. Templates are data; the merge logic (import merging,
//     last-wins collisions across the ordered extension list, apiVersion
//     skew check) lives here, in the base runtime.
//   - /bin/materialize writes a manifest of runtime-owned paths
//     (.kalfda/manifest) and prunes stale entries from the previous
//     manifest before regenerating
package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const runtimeDir = "/opt/kalfda/runtime"

// extensionsStageDir is where the caller (kalf / the operator) stages
// the selected extensions' /opt/kalfda content for /bin/create - the
// create-time equivalent of the build preamble's
// .kalfda/managed/<order>-<name>/ layout. /bin/create needs it to
// render typed handler stubs for extension-provided eventtypes.
// (Materialize does NOT read this: it reads the function tree's
// .kalfda/managed/, staged by the preamble.)
const extensionsStageDir = "/extensions"

// supportedKalfYamlVersions: the kalf.yaml schema versions this runtime
// understands. A newer declared version is a hard error, never
// best-effort parsing.
var supportedKalfYamlVersions = []string{"kalfda.org/function/v1alpha1"}

// eventtypeAPIVersion: the eventtype-template schema version this
// runtime understands (skew-checked like kalf.yaml's apiVersion).
const eventtypeAPIVersion = "kalfda.org/eventtype/v1alpha1"

type config struct {
	apiVersion string
	runtime    string
	extensions []string
	interface_ string
	eventtypes []string
}

func parseSimpleYaml(data string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, ":"); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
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

func parseKalfYaml(path string) (config, error) {
	var c config
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	cfg := parseSimpleYaml(string(data))

	c.apiVersion = cfg["apiVersion"]
	if c.apiVersion == "" {
		return c, fmt.Errorf("kalf.yaml has no apiVersion (re-create the function via /bin/create)")
	}
	supported := false
	for _, v := range supportedKalfYamlVersions {
		if v == c.apiVersion {
			supported = true
		}
	}
	if !supported {
		return c, fmt.Errorf("this runtime supports kalf.yaml versions %v, not %q "+
			"(the function requires tooling that understands %s)", supportedKalfYamlVersions, c.apiVersion, c.apiVersion)
	}

	c.runtime = cfg["runtime"]
	c.extensions = parseCSV(cfg["extensions"])
	c.interface_ = cfg["interface"]
	if c.interface_ == "" {
		c.interface_ = "typed"
	}
	// eventtypes (list) with eventtype (single) as the PoC-compatible fallback
	c.eventtypes = parseCSV(cfg["eventtypes"])
	if len(c.eventtypes) == 0 {
		if et := cfg["eventtype"]; et != "" {
			c.eventtypes = []string{et}
		} else {
			c.eventtypes = []string{"http"}
		}
	}
	return c, nil
}

// methodName derives the handler method name from an eventtype:
// com.acme.OrderShipped -> onOrderShipped (the typed-interface
// convention).
func methodName(eventtype string) string {
	last := eventtype
	if i := strings.LastIndex(last, "."); i >= 0 {
		last = last[i+1:]
	}
	var b strings.Builder
	b.WriteString("on")
	for _, part := range strings.FieldsFunc(last, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') }) {
		if part == "" {
			continue
		}
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// eventtype templates (schema kalfda.org/eventtype/v1alpha1)
// ---------------------------------------------------------------------------

type eventTypeTemplate struct {
	path            string // for error messages
	apiVersion      string
	eventtype       string
	imports         []string // merged into the generated main.go
	stubImports     []string // merged into handler.go at create time
	adapter         string   // rendered into the generated dispatch map
	handlerStub     string   // rendered into handler.go at create time
	testStub        string   // rendered into handler_test.go (optional)
	testStubImports []string
}

// loadEventTypeTemplates scans a staged-extensions root
// (<root>/<order>-<name>/eventtypes/<eventtype>.yaml), in order: later
// directories override earlier ones on eventtype collision (last wins,
// matching the fragment-merge convention - kalf.yaml's extension order
// is the tiebreaker for same-eventtype template collisions).
//
// The same loader serves both roots: <src>/.kalfda/managed (materialize;
// staged by the build preamble) and /extensions (create; staged by the
// caller).
func loadEventTypeTemplates(root string) (map[string]eventTypeTemplate, error) {
	out := map[string]eventTypeTemplate{}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		etDir := filepath.Join(root, e.Name(), "eventtypes")
		files, err := os.ReadDir(etDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".yaml") {
				continue
			}
			path := filepath.Join(etDir, f.Name())
			t, err := parseEventTypeTemplate(path)
			if err != nil {
				return nil, err
			}
			eventtype := strings.TrimSuffix(f.Name(), ".yaml")
			if t.eventtype != "" && t.eventtype != eventtype {
				return nil, fmt.Errorf("%s: eventtype %q does not match file name %q", path, t.eventtype, eventtype)
			}
			out[eventtype] = t
		}
	}
	return out, nil
}

// parseEventTypeTemplate parses the small YAML subset the eventtype
// template schema uses: scalars, `key: |` block scalars and `- item`
// lists.
func parseEventTypeTemplate(path string) (eventTypeTemplate, error) {
	var t eventTypeTemplate
	t.path = path
	data, err := os.ReadFile(path)
	if err != nil {
		return t, err
	}

	var listKey string
	var blockKey string
	var blockLines []string

	setList := func(key string, item string) {
		switch key {
		case "imports":
			t.imports = append(t.imports, item)
		case "stubImports":
			t.stubImports = append(t.stubImports, item)
		case "testStubImports":
			t.testStubImports = append(t.testStubImports, item)
		}
	}
	flushBlock := func() {
		if blockKey == "" {
			return
		}
		val := dedent(blockLines)
		switch blockKey {
		case "adapter":
			t.adapter = val
		case "handlerStub":
			t.handlerStub = val
		case "testStub":
			t.testStub = val
		}
		blockKey, blockLines = "", nil
	}

	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		if blockKey != "" {
			if line == "" || line[0] == ' ' || line[0] == '\t' {
				blockLines = append(blockLines, line)
				continue
			}
			flushBlock()
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if listKey != "" && strings.HasPrefix(trimmed, "- ") {
			setList(listKey, strings.TrimSpace(strings.TrimPrefix(trimmed, "- ")))
			continue
		}
		listKey = ""
		if strings.HasSuffix(trimmed, "|") {
			blockKey = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(trimmed, "|")), ":"))
			blockLines = nil
			continue
		}
		if k, v, ok := strings.Cut(trimmed, ":"); ok {
			v = strings.TrimSpace(v)
			switch strings.TrimSpace(k) {
			case "apiVersion":
				t.apiVersion = v
			case "eventtype":
				t.eventtype = v
			default:
				if v == "" {
					listKey = strings.TrimSpace(k)
				}
			}
		}
	}
	flushBlock()

	if t.apiVersion != eventtypeAPIVersion {
		return t, fmt.Errorf("%s: eventtype template apiVersion %q not supported by this runtime (supports %s)",
			path, t.apiVersion, eventtypeAPIVersion)
	}
	return t, nil
}

// dedent strips the common leading whitespace of the block-scalar lines.
func dedent(lines []string) string {
	prefix := ""
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		p := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		if prefix == "" || len(p) < len(prefix) {
			prefix = p
		}
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(strings.TrimPrefix(l, prefix))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// render substitutes @KEY@ placeholders from the given values.
func render(tpl string, values map[string]string) string {
	out := tpl
	for k, v := range values {
		out = strings.ReplaceAll(out, "@"+k+"@", v)
	}
	return out
}

// templateValues are the placeholders available in every template block.
func templateValues(eventtype string) map[string]string {
	return map[string]string{
		"KALFDA_EVENTTYPE": eventtype,
		"KALFDA_METHOD":    methodName(eventtype),
	}
}

func readRuntimeName() string {
	data, err := os.ReadFile(filepath.Join(runtimeDir, "runtime.yaml"))
	if err != nil {
		return "unknown-runtime"
	}
	return parseSimpleYaml(string(data))["name"]
}

// ---------------------------------------------------------------------------
// manifest: runtime-owned file list + pruning
// ---------------------------------------------------------------------------

// manifestPath is the runtime-owned file list, one path per line,
// relative to the source root. Written on every materialize; read to
// prune stale entries (paths an older runtime version generated but the
// current one no longer does) before regenerating.
const manifestRel = ".kalfda/manifest"

func readManifest(src string) map[string]bool {
	out := map[string]bool{}
	data, err := os.ReadFile(filepath.Join(src, manifestRel))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out[line] = true
		}
	}
	return out
}

func writeManifest(src string, owned []string) error {
	sort.Strings(owned)
	var b strings.Builder
	for _, p := range owned {
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		b.WriteString(rel + "\n")
	}
	return os.WriteFile(filepath.Join(src, manifestRel), []byte(b.String()), 0o644)
}

// ---------------------------------------------------------------------------
// dispatch assembly (ONE code path: default and template eventtypes
// both flow through here)
// ---------------------------------------------------------------------------

// assembleDispatch renders the dispatch-map entries for the eventtype
// list. For an eventtype with a template, the template's adapter block
// is rendered (it bridges the runtime's envelope handler to the typed
// handler) and the template's imports are collected for main.go.
// Without a template, the default entry dispatches directly to the
// generated envelope-shaped handler method.
func assembleDispatch(eventtypes []string, templates map[string]eventTypeTemplate) (dispatch string, extraImports []string) {
	var b strings.Builder
	seen := map[string]bool{}
	addImports := func(imports []string) {
		for _, im := range imports {
			if !seen[im] {
				seen[im] = true
				extraImports = append(extraImports, im)
			}
		}
	}
	for _, et := range eventtypes {
		if t, ok := templates[et]; ok {
			b.WriteString(render(t.adapter, templateValues(et)))
			addImports(t.imports)
		} else {
			// the default "adapter": direct dispatch to the
			// envelope-shaped handler method
			fmt.Fprintf(&b, "\t%q: %s,\n", et, methodName(et))
		}
	}
	return b.String(), extraImports
}

// ---------------------------------------------------------------------------
// materialize
// ---------------------------------------------------------------------------

func copyTree(src, dst string) ([]string, error) {
	var written []string
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		out := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.WriteFile(out, data, 0o644); err != nil {
			return err
		}
		written = append(written, out)
		return nil
	})
	return written, err
}

// doMaterialize generates all boilerplate for an existing function tree.
//
// Runtime-owned state: the generated files at the source root (main.go,
// go.mod, .gitignore), the managed framework library copy under
// .kalfda/runtime-lib/, and the manifest itself. Everything else -
// handler.go, handler_test.go, kalf.yaml, anything the user added - is
// user-owned and never touched.
//
// Extension inputs (one directory per composed extension, ordered) are
// materialized into .kalfda/managed/<order>-<name>/ by the platform
// preamble's src stage BEFORE this runs; their go.mod module paths are
// merged into the generated root go.mod, and their eventtype templates
// (managed/*/eventtypes/*.yaml) drive typed dispatch here.
func doMaterialize(src string) error {
	if _, err := os.Stat(filepath.Join(src, "kalf.yaml")); err != nil {
		return fmt.Errorf("no kalf.yaml in %s (did you mean 'create'?)", src)
	}
	cfg, err := parseKalfYaml(filepath.Join(src, "kalf.yaml"))
	if err != nil {
		return err
	}

	out := filepath.Join(src, ".kalfda")

	// --- eventtype templates from the composed extensions ---
	templates, err := loadEventTypeTemplates(filepath.Join(src, ".kalfda", "managed"))
	if err != nil {
		return err
	}
	for _, et := range cfg.eventtypes {
		if _, ok := templates[et]; !ok {
			continue
		}
		fmt.Printf("Typed eventtype %s (template from extension)\n", et)
	}

	// --- prune stale runtime-owned files from the previous manifest ---
	oldOwned := readManifest(src)

	// --- regenerate the runtime-owned set ---
	libFiles, err := copyTree(filepath.Join(runtimeDir, "lib"), filepath.Join(out, "runtime-lib"))
	if err != nil {
		return err
	}

	// extension inputs -> generated go.mod entries (sources used in place)
	goMod := "module function\n\ngo 1.24\n\nrequire vendor.com/kalfda/go-runtime v1.2.0\nreplace vendor.com/kalfda/go-runtime => ./.kalfda/runtime-lib\n"
	if managedInputs, err := os.ReadDir(filepath.Join(src, ".kalfda/managed")); err == nil {
		for _, e := range managedInputs {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			in := filepath.Join(src, ".kalfda/managed", name)

			// module path from the lib's own go.mod
			module := "example.com/" + name
			if data, err := os.ReadFile(filepath.Join(in, "go.mod")); err == nil {
				for _, l := range strings.Split(string(data), "\n") {
					if m, ok := strings.CutPrefix(strings.TrimSpace(l), "module "); ok {
						module = strings.TrimSpace(m)
						break
					}
				}
			}

			goMod += fmt.Sprintf("require %s v0.0.0\nreplace %s => ./.kalfda/managed/%s\n", module, module, name)
			fmt.Printf("Merged managed library %s (module %s)\n", name, module)
		}
	}

	// dispatch entries + template imports (one assembly path for
	// default and template eventtypes alike)
	dispatch, extraImports := assembleDispatch(cfg.eventtypes, templates)

	mainTpl, err := os.ReadFile(filepath.Join(runtimeDir, "main.go.tpl"))
	if err != nil {
		return err
	}
	mainGo := render(string(mainTpl), map[string]string{
		"KALFDA_RUNTIME": cfg.runtime,
		"DISPATCH":       dispatch,
		"EXTRA_IMPORTS":  importLines(extraImports),
	})

	gitignore := "# managed by kalfda - do not edit\n/.kalfda/\n/go.mod\n/main.go\n/bin/\n"

	rootFiles := map[string]string{
		"main.go":    mainGo,
		"go.mod":     goMod,
		".gitignore": gitignore,
	}
	owned := append([]string{}, libFiles...)
	for name, content := range rootFiles {
		p := filepath.Join(src, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return err
		}
		owned = append(owned, p)
	}

	// --- prune: old manifest entries the new set no longer owns ---
	newOwned := map[string]bool{}
	for _, p := range owned {
		newOwned[p] = true
	}
	for rel := range oldOwned {
		p := filepath.Join(src, rel)
		if !newOwned[p] {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
			fmt.Printf("Pruned stale runtime-owned file %s\n", rel)
		}
	}

	if err := writeManifest(src, owned); err != nil {
		return err
	}

	fmt.Printf("Materialized %s (runtime=%s interface=%s eventtypes=%v extensions=%v)\n",
		src, cfg.runtime, cfg.interface_, cfg.eventtypes, cfg.extensions)
	return nil
}

// importLines renders go import lines (sorted, deduped) for the
// generated main.go's @EXTRA_IMPORTS@ placeholder.
func importLines(imports []string) string {
	if len(imports) == 0 {
		return ""
	}
	sort.Strings(imports)
	var b strings.Builder
	for _, im := range imports {
		b.WriteString("\t\"" + im + "\"\n")
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// create
// ---------------------------------------------------------------------------

// default handler/test method blocks (used for eventtypes with no
// extension template): the envelope-shaped typed interface.
const defaultMethodBlock = `// Handles events of type: @KALFDA_EVENTTYPE@
func @KALFDA_METHOD@(_ context.Context, ev event.Event) (string, error) {
	return fmt.Sprintf("processed %s event (%d bytes)", ev.Type, len(ev.Body)), nil
}

`

const defaultTestMethodBlock = `func Test@KALFDA_TESTNAME@(t *testing.T) {
	res, err := @KALFDA_METHOD@(context.Background(), event.Event{
		Type: "@KALFDA_EVENTTYPE@",
		Body: []byte("test payload"),
	})
	if err != nil {
		t.Fatalf("@KALFDA_METHOD@ failed: %v", err)
	}
	if res == "" {
		t.Fatal("@KALFDA_METHOD@ returned an empty result")
	}
	t.Logf("@KALFDA_METHOD@ returned: %s", res)
}

`

// doCreate initializes a new function directory with the user-owned
// files - written exactly once, never overwritten (the ownership rule:
// runtime-owned files are regenerated on every build; user-owned files
// are written only by /bin/create, once).
//
// Extension inputs are read from the caller-staged /extensions root
// (same layout as the build preamble's .kalfda/managed): only the
// eventtype templates are consumed here, to render typed handler stubs.
func doCreate(dir string, eventtypes, extensions []string, iface string) error {
	meta := readRuntimeName()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if iface == "" {
		iface = "typed"
	}
	if len(eventtypes) == 0 {
		eventtypes = []string{"http"}
	}

	templates, err := loadEventTypeTemplates(extensionsStageDir)
	if err != nil {
		return err
	}

	kalfYaml := "apiVersion: kalfda.org/function/v1alpha1\n" +
		fmt.Sprintf("runtime: %s\ninterface: %s\n", meta, iface) +
		fmt.Sprintf("eventtypes: %s\n", strings.Join(eventtypes, ","))
	if len(extensions) > 0 {
		kalfYaml += fmt.Sprintf("extensions: %s\n", strings.Join(extensions, ","))
	}

	handlerTpl, err := os.ReadFile(filepath.Join(runtimeDir, "handler.go.tpl"))
	if err != nil {
		return err
	}
	handlerTestTpl, err := os.ReadFile(filepath.Join(runtimeDir, "handler_test.go.tpl"))
	if err != nil {
		return err
	}

	// handler methods: per-eventtype, from the extension's template
	// (typed payload) or the runtime's default (envelope-shaped)
	var methods, testMethods strings.Builder
	handlerImports := map[string]bool{"context": true}
	testImports := map[string]bool{}
	anyDefault := false
	for _, et := range eventtypes {
		values := templateValues(et)
		if t, ok := templates[et]; ok {
			methods.WriteString(render(t.handlerStub, values))
			for _, im := range t.stubImports {
				handlerImports[im] = true
			}
			if t.testStub != "" {
				testMethods.WriteString(render(t.testStub, values))
				for _, im := range t.testStubImports {
					testImports[im] = true
				}
			}
		} else {
			anyDefault = true
			methods.WriteString(render(defaultMethodBlock, values))
			testMethods.WriteString(render(defaultTestMethodBlock, withTestName(values)))
			for _, im := range []string{"fmt", "vendor.com/kalfda/go-runtime/event"} {
				handlerImports[im] = true
			}
			for _, im := range []string{"context", "testing", "vendor.com/kalfda/go-runtime/event"} {
				testImports[im] = true
			}
		}
	}
	_ = anyDefault

	handler := render(string(handlerTpl), map[string]string{
		"KALFDA_RUNTIME": meta,
		"IMPORTS_BLOCK":  importBlock(handlerImports),
		"METHODS":        methods.String(),
	})
	handlerTest := render(string(handlerTestTpl), map[string]string{
		"KALFDA_RUNTIME": meta,
		"IMPORTS_BLOCK":  importBlock(testImports),
		"TEST_METHODS":   testMethods.String(),
	})

	for name, content := range map[string]string{
		"kalf.yaml":       kalfYaml,
		"handler.go":      handler,
		"handler_test.go": handlerTest,
	} {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return fmt.Errorf("refusing to overwrite existing %s", p)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return err
		}
	}

	fmt.Printf("Created function in %s (runtime=%s interface=%s eventtypes=%v extensions=%v)\n", dir, meta, iface, eventtypes, extensions)
	fmt.Println("Only user-owned (git-committable) files were written; the tree")
	fmt.Println("is always materialized later: 'kalf materialize' locally, or the Containerfile")
	fmt.Println("src stage in a build")
	return nil
}

// withTestName adds the Go test-name casing placeholder
// (onOrderCreated -> TestOnOrderCreated).
func withTestName(values map[string]string) map[string]string {
	m := methodName(values["KALFDA_EVENTTYPE"])
	out := map[string]string{}
	for k, v := range values {
		out[k] = v
	}
	out["KALFDA_TESTNAME"] = strings.ToUpper(m[:2]) + m[2:]
	return out
}

// importBlock renders a go import block from a set (or empty when the
// set is empty - an empty import block would not compile).
func importBlock(imports map[string]bool) string {
	if len(imports) == 0 {
		return ""
	}
	var list []string
	for im := range imports {
		list = append(list, im)
	}
	sort.Strings(list)
	var b strings.Builder
	b.WriteString("import (\n")
	for _, im := range list {
		b.WriteString("\t\"" + im + "\"\n")
	}
	b.WriteString(")\n\n")
	return b.String()
}

func main() {
	mode := "materialize"
	base := filepath.Base(os.Args[0])
	if len(os.Args) > 1 && os.Args[1] == "create" {
		base = "create"
	}
	if base == "create" {
		mode = "create"
	}

	switch mode {
	case "create":
		args := os.Args[1:]
		if len(args) > 0 && args[0] == "create" {
			args = args[1:]
		}
		fs := flag.NewFlagSet("create", flag.ExitOnError)
		iface := fs.String("interface", "typed", "handler interface: typed | cloudevents | http")
		var eventtypes, extensions []string
		fs.Func("eventtype", "event type the function handles (repeatable)", func(s string) error {
			eventtypes = append(eventtypes, s)
			return nil
		})
		fs.Func("extension", "extension the function composes (repeatable, ordered)", func(s string) error {
			extensions = append(extensions, s)
			return nil
		})
		fs.Parse(args)
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: create [--eventtype TYPE]... [--extension NAME]... [--interface I] DIR")
			os.Exit(2)
		}
		if err := doCreate(fs.Arg(0), eventtypes, extensions, *iface); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	default:
		src := "/src"
		if len(os.Args) > 1 {
			src = os.Args[1]
		}
		if err := doMaterialize(src); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	}
}
