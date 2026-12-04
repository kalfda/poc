// Package compose renders the two-part Containerfile for a function
// build: the platform-rendered materialization preamble (extension
// stages + the "src" stage) followed by the runtime's build
// Containerfile. This is the same composition `kalf` renders locally -
// byte-identical by construction.
package compose

import (
	"fmt"
	"sort"
	"strings"
)

// BuildArg is one named image input, digest-pinned.
type BuildArg struct {
	Name string // Containerfile ARG identifier (toolkit, base, ext_aws, ...)
	Ref  string // digest-pinned reference
}

// ArgName derives the Containerfile ARG name for an input-set key:
// "runtime/toolkit" -> "toolkit", "extension/aws" -> "ext_aws".
func ArgName(inputKey string) string {
	kind, name, _ := strings.Cut(inputKey, "/")
	if kind == "extension" {
		return "ext_" + name
	}
	return name
}

// Render composes the full Containerfile. toolkitRef is the digest-pinned
// toolkit image (the "src" stage base); args carries every input (the
// toolkit/base ARGs the runtime's Containerfile declares, plus one per
// extension); runtimeContainerfile is the runtime-owned second half
// (everything from the "src" stage down).
func Render(toolkitRef string, args []BuildArg, runtimeContainerfile string) string {
	ordered := append([]BuildArg{}, args...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })

	var b strings.Builder
	// --- global ARG header: every image input, runtime's and extensions'
	for _, a := range ordered {
		fmt.Fprintf(&b, "ARG %s\n", a.Name)
	}

	// --- one stage per selected extension
	for _, a := range ordered {
		if strings.HasPrefix(a.Name, "ext_") {
			fmt.Fprintf(&b, "\nFROM $%s AS %s\n", a.Name, a.Name)
		}
	}

	// --- the "src" stage: sources on top, extensions materialized in,
	// then the runtime's materialize logic (the seam contract)
	b.WriteString("\n# --- platform-rendered materialization preamble ---\n")
	fmt.Fprintf(&b, "FROM %s AS src\n", toolkitRef)
	b.WriteString("COPY . /src/\n")
	n := 0
	for _, a := range ordered {
		if strings.HasPrefix(a.Name, "ext_") {
			n++
			fmt.Fprintf(&b, "COPY --from=%s /opt/kalfda /src/.kalfda/managed/%d-%s\n", a.Name, n, strings.TrimPrefix(a.Name, "ext_"))
		}
	}
	b.WriteString("RUN /bin/materialize /src\n")

	// --- the runtime-owned build Containerfile
	b.WriteString("\n# --- runtime-owned build Containerfile (from the toolkit image) ---\n")
	b.WriteString(strings.TrimRight(runtimeContainerfile, "\n") + "\n")
	return b.String()
}
