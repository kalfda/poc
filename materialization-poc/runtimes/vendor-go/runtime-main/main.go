// The runtime's binaries. One source builds the entry points:
//
//	/bin/materialize - materialize mode: generate boilerplate into an
//	                existing function source tree (kalf.yaml must exist)
//	/bin/create   - create mode: initialize a new function directory
//	                (kalf.yaml + handler.go + handler_test.go) - user-owned
//	                files ONLY. The tree itself is always materialized via
//	                the composed Containerfile's "src" target (see kalf
//	                materialize), so functions composing extensions behave
//	                identically everywhere.
//
// (/bin/test is a plain script, test.sh - it only needs `go test`.)
//
// All are compiled from this source; the mode is selected via argv[0]
// (or an explicit "create" first argument).
package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const runtimeDir = "/opt/kalfda/runtime"

type config struct {
	runtime    string
	extensions []string
	eventtype  string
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

func parseKalfYaml(path string) (config, error) {
	var c config
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	cfg := parseSimpleYaml(string(data))
	c.runtime = cfg["runtime"]
	if exts := cfg["extensions"]; exts != "" {
		for _, e := range strings.Split(exts, ",") {
			if e = strings.TrimSpace(e); e != "" {
				c.extensions = append(c.extensions, e)
			}
		}
	}
	c.eventtype = cfg["eventtype"]
	if c.eventtype == "" {
		c.eventtype = "http"
	}
	return c, nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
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
		return os.WriteFile(out, data, 0o644)
	})
}

// render substitutes @KEY@ placeholders from the given values.
func render(tpl string, values map[string]string) string {
	out := tpl
	for k, v := range values {
		out = strings.ReplaceAll(out, "@"+k+"@", v)
	}
	return out
}

// runtimeName is the runtime image's name, read from its self-description
// file (what the imported Runtime CR / image labels would carry). This is
// runtime-managed state - functions never record it.
func readRuntimeName() string {
	data, err := os.ReadFile(filepath.Join(runtimeDir, "runtime.yaml"))
	if err != nil {
		return "unknown-runtime"
	}
	return parseSimpleYaml(string(data))["name"]
}

// doMaterialize generates all boilerplate for an existing function tree.
//
// Functions composing extensions have the extension inputs materialized
// directly into <src>/.kalfda/managed/<order>-<name>/ BEFORE this runs
// (via the platform preamble's src stage - which is also what "kalf
// materialize" builds locally). Materialization merges those inputs into
// the generated go.mod: their module entries point at the
// already-materialized sources under .kalfda/managed/<order>-<name>/.
func doMaterialize(src string) error {
	if _, err := os.Stat(filepath.Join(src, "kalf.yaml")); err != nil {
		return fmt.Errorf("no kalf.yaml in %s (did you mean 'create'?)", src)
	}
	cfg, err := parseKalfYaml(filepath.Join(src, "kalf.yaml"))
	if err != nil {
		return err
	}

	// Runtime-owned generated files live under .kalfda/ so they are clearly
	// separated from user code and can be regenerated at will.
	out := filepath.Join(src, ".kalfda")
	if err := os.RemoveAll(filepath.Join(out, "runtime-lib")); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(runtimeDir, "lib"), filepath.Join(out, "runtime-lib")); err != nil {
		return err
	}

	// Extension inputs (one directory per composed extension, ordered),
	// already materialized into .kalfda/managed/<order>-<name>/ by the
	// platform preamble's src stage. Only the generated go.mod entries
	// are merged here - the sources are used in place.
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

	mainTpl, err := os.ReadFile(filepath.Join(runtimeDir, "main.go.tpl"))
	if err != nil {
		return err
	}
	mainGo := render(string(mainTpl), map[string]string{"KALFDA_EVENTTYPE": cfg.eventtype})

	// Generated, runtime-owned files at the source root (gitignored by the
	// materialization so nothing generated ever gets committed).
	gitignore := "# managed by kalfda - do not edit\n/.kalfda/\n/go.mod\n/main.go\n/bin/\n"

	files := map[string]string{
		"main.go":    mainGo,
		"go.mod":     goMod,
		".gitignore": gitignore,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0o644); err != nil {
			return err
		}
	}

	fmt.Printf("Materialized %s (runtime=%s eventtype=%s extensions=%v)\n", src, cfg.runtime, cfg.eventtype, cfg.extensions)
	return nil
}

// doCreate initializes a new function directory with the user-owned files.
// The runtime comes from the image's self-description; the ordered
// extension list is passed by the caller (kalf / the operator), since it
// is the function's choice, not the runtime's - extensions are composed
// per-function via kalf.yaml.
func doCreate(dir, eventtype string, extensions []string) error {
	meta := readRuntimeName()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	kalfYaml := fmt.Sprintf("runtime: %s\neventtype: %s\n",
		meta, eventtype)
	if len(extensions) > 0 {
		kalfYaml += fmt.Sprintf("extensions: %s\n", strings.Join(extensions, ","))
	}
	handlerTpl, err := os.ReadFile(filepath.Join(runtimeDir, "handler.go.tpl"))
	if err != nil {
		return err
	}
	handler := render(string(handlerTpl), map[string]string{"KALFDA_EVENTTYPE": eventtype, "KALFDA_RUNTIME": meta})

	// The test stub is written once, next to the handler stub - same
	// ownership rule (see kalfda-plan.md, "Testing"). The test framework
	// is part of the runtime's managed toolchain; everything the test
	// needs to compile is generated later, by materialization.
	testTpl, err := os.ReadFile(filepath.Join(runtimeDir, "handler_test.go.tpl"))
	if err != nil {
		return err
	}
	handlerTest := render(string(testTpl), map[string]string{"KALFDA_EVENTTYPE": eventtype})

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

	fmt.Printf("Created function in %s (runtime=%s eventtype=%s extensions=%v)\n", dir, meta, eventtype, extensions)
	fmt.Println("Only user-owned (git-committable) files were written; the tree")
	fmt.Println("is always materialized later: 'kalf materialize' locally, or the Containerfile")
	fmt.Println("src stage in a build")
	return nil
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
		eventtype := fs.String("eventtype", "http", "event type the function handles")
		var extensions []string
		fs.Func("extension", "extension the function composes (repeatable, ordered)", func(s string) error {
			extensions = append(extensions, s)
			return nil
		})
		fs.Parse(args)
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: create [--eventtype TYPE] [--extension NAME]... DIR")
			os.Exit(2)
		}
		if err := doCreate(fs.Arg(0), *eventtype, extensions); err != nil {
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
