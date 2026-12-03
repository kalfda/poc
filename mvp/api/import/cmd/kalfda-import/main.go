// kalfda-import: label-import script for kalfda Runtime and Extension
// images. Reads the OCI labels of an image (via `podman image inspect`,
// or a JSON labels file for offline use), validates them against the
// kalfda label schema, and emits the corresponding cluster-scoped CR
// YAML. With --apply, pipes the result to `oc apply -f -`.
//
// This is the prototype stand-in for the importer controller: the same
// label schema, the same one-way labels -> CR projection, run by a
// human (or CI) instead of a controller.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"

	"kalfda.dev/api/import/labels"
	"kalfda.dev/api/import/render"
)

func main() {
	apply := flag.Bool("apply", false, "pipe the rendered CR to `oc apply -f -`")
	labelsFile := flag.String("labels-file", "", "read labels from a JSON file instead of inspecting an image (offline/testing)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: kalfda-import [--apply] [--labels-file labels.json] <image-ref>\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	imageRef := flag.Arg(0)

	raw, err := readLabels(imageRef, *labelsFile)
	if err != nil {
		fatal(err)
	}

	facts, err := labels.Parse(raw, imageRef)
	if err != nil {
		fatalf("invalid labels on %s: %v", imageRef, err)
	}

	var yaml string
	if facts.Kind == labels.KindRuntime {
		yaml = render.Runtime(facts)
	} else {
		yaml = render.Extension(facts)
	}

	if *apply {
		cmd := exec.Command("oc", "apply", "-f", "-")
		cmd.Stdin = stringsReader(yaml)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fatalf("oc apply failed: %v", err)
		}
		return
	}
	fmt.Print(yaml)
}

// readLabels fetches the label map for an image. Local images come
// from podman; remote refs fall back to skopeo (registry manifest
// fetch - never executing the image).
func readLabels(imageRef, labelsFile string) (map[string]string, error) {
	if labelsFile != "" {
		data, err := os.ReadFile(labelsFile)
		if err != nil {
			return nil, err
		}
		var m map[string]string
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("labels file: %v", err)
		}
		return m, nil
	}

	if out, err := exec.Command("podman", "image", "inspect", imageRef, "--format", "{{json .Labels}}").Output(); err == nil {
		var m map[string]string
		if err := json.Unmarshal(out, &m); err != nil {
			return nil, fmt.Errorf("podman inspect: %v", err)
		}
		return m, nil
	}

	out, err := exec.Command("skopeo", "inspect", "docker://"+imageRef, "--format", "{{json .Labels}}").Output()
	if err != nil {
		return nil, fmt.Errorf("neither podman nor skopeo could inspect %s: %v", imageRef, err)
	}
	var m map[string]string
	if err := json.Unmarshal(out, &m); err != nil {
		return nil, fmt.Errorf("skopeo inspect: %v", err)
	}
	return m, nil
}

func fatal(err error) { fatalf("%v", err) }

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "kalfda-import: "+format+"\n", args...)
	os.Exit(1)
}

func stringsReader(s string) *os.File {
	r, w, err := os.Pipe()
	if err != nil {
		fatal(err)
	}
	go func() {
		w.WriteString(s)
		w.Close()
	}()
	return r
}
