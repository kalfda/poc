// The runtime's scaffolding binaries. One source builds two entry points:
//
//   /bin/scaffold - refresh mode: generate boilerplate into an existing
//                   function source tree (kalf.yaml must exist)
//   /bin/create   - create mode: initialize a new function directory
//                   (kalf.yaml + handler.go), then run the scaffold
//   /bin/meta     - print the runtime's self-description (name, base image)
//                   so tooling never has to hardcode or cache it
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
	runtime   string
	eventtype string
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

// runtimeMeta is the runtime image's self-description (what a Runtime CR
// would carry): its own name and the final base image the function is
// assembled into. This is runtime-managed state - functions never record it.
type runtimeMeta struct {
	name      string
	baseImage string
}

func readRuntimeMeta() runtimeMeta {
	data, err := os.ReadFile(filepath.Join(runtimeDir, "runtime.yaml"))
	if err != nil {
		return runtimeMeta{name: "unknown-runtime"}
	}
	m := parseSimpleYaml(string(data))
	return runtimeMeta{name: m["name"], baseImage: m["baseImage"]}
}

// doScaffold generates all boilerplate for an existing function tree.
func doScaffold(src string) error {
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

	mainTpl, err := os.ReadFile(filepath.Join(runtimeDir, "main.go.tpl"))
	if err != nil {
		return err
	}
	mainGo := render(string(mainTpl), map[string]string{"KALFDA_EVENTTYPE": cfg.eventtype})

	// Generated, runtime-owned files at the source root (gitignored by the
	// scaffold so nothing generated ever gets committed).
	goMod := "module function\n\ngo 1.24\n\nrequire vendor.com/kalfda/go-runtime v1.2.0\nreplace vendor.com/kalfda/go-runtime => ./.kalfda/runtime-lib\n"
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

	fmt.Printf("Scaffolded %s (runtime=%s eventtype=%s)\n", src, cfg.runtime, cfg.eventtype)
	return nil
}

// doCreate initializes a new function directory and scaffolds it.
func doCreate(dir, eventtype string) error {
	meta := readRuntimeMeta()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	kalfYaml := fmt.Sprintf("language: go\nruntime: %s\neventtype: %s\n",
		meta.name, eventtype)
	handlerTpl, err := os.ReadFile(filepath.Join(runtimeDir, "handler.go.tpl"))
	if err != nil {
		return err
	}
	handler := render(string(handlerTpl), map[string]string{"KALFDA_EVENTTYPE": eventtype})

	for name, content := range map[string]string{
		"kalf.yaml":  kalfYaml,
		"handler.go": handler,
	} {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return fmt.Errorf("refusing to overwrite existing %s", p)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return err
		}
	}

	fmt.Printf("Created function in %s (runtime=%s eventtype=%s)\n", dir, meta.name, eventtype)
	return doScaffold(dir)
}

func main() {
	mode := "scaffold"
	base := filepath.Base(os.Args[0])
	if len(os.Args) > 1 && os.Args[1] == "create" {
		base = "create"
	}
	switch base {
	case "create", "meta":
		mode = base
	}

	switch mode {
	case "meta":
		// Runtime self-description for tooling (kalf build etc.).
		meta := readRuntimeMeta()
		fmt.Printf("name: %s\nbaseImage: %s\n", meta.name, meta.baseImage)
	case "create":
		args := os.Args[1:]
		if len(args) > 0 && args[0] == "create" {
			args = args[1:]
		}
		fs := flag.NewFlagSet("create", flag.ExitOnError)
		eventtype := fs.String("eventtype", "http", "event type the function handles")
		fs.Parse(args)
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: create [--eventtype TYPE] DIR")
			os.Exit(2)
		}
		if err := doCreate(fs.Arg(0), *eventtype); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	default:
		src := "/src"
		if len(os.Args) > 1 {
			src = os.Args[1]
		}
		if err := doScaffold(src); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	}
}
