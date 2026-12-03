#!/bin/bash
# The quarkus-maven runtime's entry points; mode is selected via argv[0]
# (mirrors the go runtime's compiled dispatcher, in bash).
set -euo pipefail

RUNTIME_DIR=/opt/kalfda/runtime

die() { echo "ERROR: $*" >&2; exit 1; }
yaml_get() { sed -n "s/^[[:space:]]*$2:[[:space:]]*//p" "$1" | head -1; }

# Substitute @KEY@ placeholders (KEY=VAL arguments). Bash parameter
# expansion, not sed: the values may be multi-line (e.g. @METHODS@).
render_file() {
    local out; out="$(cat "$1")"
    shift
    local kv k v
    for kv in "$@"; do
        k="${kv%%=*}"; v="${kv#*=}"
        out="${out//@$k@/$v}"
    done
    printf '%s\n' "$out"
}

# kalf.yaml schema version this runtime understands (skew check: a newer
# declared version is a hard error, never best-effort parsing).
KALF_YAML_API_VERSION=kalfda.org/function/v1alpha1

# eventtypes (comma list) from kalf.yaml, single-eventtype fallback.
eventtypes_of() {
    local ets first
    ets="$(yaml_get "$1" eventtypes)"
    if [ -n "$ets" ]; then
        tr ',' '\n' <<< "$ets" | sed 's/^[[:space:]]*//;s/[[:space:]]*$//' | grep -v '^$'
    else
        first="$(yaml_get "$1" eventtype)"
        [ -n "$first" ] && echo "$first"
    fi
}

# Derive the handler method name: com.acme.OrderShipped -> onOrderShipped
method_of() {
    local base
    base="$(printf '%s' "${1##*.}" | tr -cd '[:alnum:]')"
    printf 'on%s' "${base^}"
}

do_create() {
    local dir="" iface="typed"
    local -a eventtypes=() extensions=()
    while [ $# -gt 0 ]; do
        case "$1" in
            --eventtype) eventtypes+=("$2"); shift 2 ;;
            --extension) extensions+=("$2"); shift 2 ;;
            --interface) iface="$2"; shift 2 ;;
            *) dir="$1"; shift ;;
        esac
    done
    [ -n "$dir" ] || die "usage: create [--eventtype TYPE]... [--extension NAME]... [--interface I] DIR"
    [ "${#eventtypes[@]}" -gt 0 ] || eventtypes=(http)

    local runtime
    runtime="$(yaml_get "$RUNTIME_DIR/runtime.yaml" name)"

    local f
    for f in kalf.yaml src/main/java/function/Function.java \
             src/test/java/function/FunctionTest.java; do
        [ -e "$dir/$f" ] && die "refusing to overwrite existing $dir/$f"
    done
    mkdir -p "$dir/src/main/java/function" "$dir/src/test/java/function"

    # one method block per eventtype (typed interface: one handler per
    # eventtype, dispatched on the CloudEvents type by the funqy binding)
    local et method methods test_methods
    methods=""; test_methods=""
    for et in "${eventtypes[@]}"; do
        method="$(method_of "$et")"
        methods+="$(render_file "$RUNTIME_DIR/FunqMethod.java.tpl" "EVENTTYPE=$et" "METHOD=$method")"
        test_methods+="$(render_file "$RUNTIME_DIR/FunqTestMethod.java.tpl" "EVENTTYPE=$et" "METHOD=$method")"
    done
    render_file "$RUNTIME_DIR/Function.java.tpl" "RUNTIME=$runtime" "METHODS=$methods" \
        > "$dir/src/main/java/function/Function.java"
    # the test stub is written once, next to the handler stub - same
    # ownership rule (see kalfda-plan.md, "Testing")
    render_file "$RUNTIME_DIR/FunctionTest.java.tpl" "RUNTIME=$runtime" "TEST_METHODS=$test_methods" \
        > "$dir/src/test/java/function/FunctionTest.java"
    {
        echo "apiVersion: $KALF_YAML_API_VERSION"
        echo "runtime: $runtime"
        echo "interface: $iface"
        echo "eventtypes: $(IFS=,; echo "${eventtypes[*]}")"
        # the ordered extension list is the function's choice (passed by
        # kalf / the operator), not the runtime's
        [ "${#extensions[@]}" -gt 0 ] && echo "extensions: $(IFS=,; echo "${extensions[*]}")"
    } > "$dir/kalf.yaml"

    echo "Created function in $dir (runtime=$runtime interface=$iface eventtypes=${eventtypes[*]} extensions=${extensions[*]:-none})"
    echo "Only user-owned (git-committable) files were written; the tree"
    echo "is always materialized later: 'kalf materialize' locally, or the"
    echo "Containerfile src stage in a build"
}

# --- fragment merge: THE core of the extension model ----------------------
# Extension images ship declarative fragments (never scripts). Each
# extension composed by the function (ordered, from kalf.yaml) is
# materialized by the platform preamble into
# <src>/.kalfda/managed/<order>-<name>/ and may carry a fragment.yaml
# (schema kalfda.org/dependencies/v1alpha1):
#
#   boms:          # -> merged into <dependencyManagement> (pom imports)
#     - g:a:v
#   dependencies:  # -> merged into <dependencies> (version optional: from BOM)
#     - g:a[:v]
#
# Merge rules (owned by THIS runtime, applied identically everywhere):
#   * deterministic ordering: entries sorted by g:a across all fragments
#   * dedup by g:a
#   * the same g:a with different versions in different fragments is a
#     HARD ERROR (never silent last-writer-wins)
merge_fragments() {
    local src="$1" boms deps
    boms="$(mktemp)"; deps="$(mktemp)"

    # the runtime's own contribution is just another fragment entry:
    # funqy (HTTP binding, version managed by the quarkus platform BOM)
    # and the managed test framework (JUnit 5, also BOM-managed - the
    # test framework is part of the runtime's managed dependency set,
    # see kalfda-plan.md "Testing")
    echo "io.quarkus:quarkus-funqy-http" >> "$deps"
    echo "org.junit.jupiter:junit-jupiter" >> "$deps"

    local frag
    for frag in "$src"/.kalfda/managed/*/fragment.yaml; do
        [ -f "$frag" ] || continue
        sed -n '/^boms:/,/^[A-Za-z]/p' "$frag" \
            | sed -n 's/^[[:space:]]*-[[:space:]]*//p' >> "$boms"
        sed -n '/^dependencies:/,/^[A-Za-z]/p' "$frag" \
            | sed -n 's/^[[:space:]]*-[[:space:]]*//p' >> "$deps"
        echo "Merged extension fragment: $frag" >&2
    done

    local file
    for file in "$boms" "$deps"; do
        awk -F: 'NF>=2 { key=$1":"$2; v=(NF>=3?$3:"");
                if (seen[key]!="" && seen[key]!=v) {
                    print "conflict on "key": \""seen[key]"\" vs \""v"\"" > "/dev/stderr"; bad=1
                } else { seen[key]=v; print $0 }
             }' "$file" | sort -u > "$file.ok" && mv "$file.ok" "$file" \
            || die "fragment version conflict (see above)"
    done

    # render maven <dependency> XML blocks
    render_entries() {
        local entry g rest a v out=""
        while IFS= read -r entry; do
            [ -n "$entry" ] || continue
            g="${entry%%:*}"; rest="${entry#*:}"; a="${rest%%:*}"
            out+="      <dependency>$NL        <groupId>$g</groupId>$NL        <artifactId>$a</artifactId>$NL"
            case "$entry" in *:*:*) out+="        <version>${rest#*:}</version>$NL" ;; esac
            if [ "$1" = bom ]; then
                out+="        <type>pom</type>$NL        <scope>import</scope>$NL"
            fi
            out+="      </dependency>$NL"
        done
        printf '%s' "$out"
    }
    NL='
'
    BOMS_XML="$(render_entries bom < "$boms")"
    DEPS_XML="$(render_entries dep < "$deps")"
}

do_materialize() {
    local src="${1:-/src}"
    [ -f "$src/kalf.yaml" ] || die "no kalf.yaml in $src (did you mean 'create'?)"

    # kalf.yaml apiVersion skew check (hard-fail on a newer schema)
    local apiVersion
    apiVersion="$(yaml_get "$src/kalf.yaml" apiVersion)"
    [ -n "$apiVersion" ] || die "kalf.yaml has no apiVersion (re-create the function via /bin/create)"
    [ "$apiVersion" = "$KALF_YAML_API_VERSION" ] \
        || die "this runtime supports kalf.yaml version $KALF_YAML_API_VERSION, not '$apiVersion'"

    local quarkus_version
    quarkus_version="$(yaml_get "$RUNTIME_DIR/runtime.yaml" quarkusVersion)"

    merge_fragments "$src"

    # splice the (multi-line) merged XML blocks into the pom template.
    # sed's `r` command reads file contents after the marker line; `d`
    # removes the marker. (Plain s/// cannot substitute newlines.)
    local boms_f deps_f
    boms_f="$(mktemp)"; deps_f="$(mktemp)"
    printf '%s' "$BOMS_XML" > "$boms_f"
    printf '%s' "$DEPS_XML" > "$deps_f"
    sed -e '/^@BOMS@$/r '"$boms_f" -e '/^@BOMS@$/d' \
        -e '/^@DEPENDENCIES@$/r '"$deps_f" -e '/^@DEPENDENCIES@$/d' \
        -e "s|@QUARKUS_VERSION@|$quarkus_version|g" \
        "$RUNTIME_DIR/pom.xml.tpl" > "$src/pom.xml"

    cat > "$src/.gitignore" <<'EOF'
# managed by kalfda - do not edit
/.kalfda/
/pom.xml
/target/
EOF

    # manifest of runtime-owned paths + pruning of stale entries (paths
    # an older runtime version generated but this one no longer does)
    local manifest="$src/.kalfda/manifest" owned="pom.xml .gitignore" rel
    if [ -f "$manifest" ]; then
        while IFS= read -r rel; do
            [ -n "$rel" ] || continue
            case " $owned " in *" $rel "*) continue ;; esac
            rm -f "$src/$rel" && echo "Pruned stale runtime-owned file $rel" >&2
        done < "$manifest"
    fi
    mkdir -p "$src/.kalfda"
    printf '%s\n' $owned > "$manifest"

    echo "Materialized $src (quarkus=$quarkus_version eventtypes=$(eventtypes_of "$src/kalf.yaml" | paste -sd, -))"
}

do_test() {
    local src="${1:-/src}"
    cd "$src"
    mvn -B test
    echo "Tests passed in $src"
}

do_build() {
    local src="${1:-/src}"
    cd "$src"
    # -DskipTests on purpose: /bin/build stays pure (materialized tree in,
    # artifact out) - tests are a separate target (/bin/test, the "test"
    # stage), see kalfda-plan.md "Testing"
    mvn -B package -DskipTests
    [ -d "$src/target/quarkus-app" ] || die "no target/quarkus-app output"
    echo "Built $src/target/quarkus-app/quarkus-run.jar"
}

MODE="$(basename "$0")"
[ "${1:-}" = "create" ] && MODE=create   # explicit-mode invocation, like the Go runtime

case "$MODE" in
    create)     [ "${1:-}" = "create" ] && shift   # only drop a literal 'create' arg
             do_create "$@" ;;
    materialize) do_materialize "${1:-/src}" ;;
    build)    do_build "${1:-/src}" ;;
    test)     do_test "${1:-/src}" ;;
    *) die "unknown mode $MODE" ;;
esac
