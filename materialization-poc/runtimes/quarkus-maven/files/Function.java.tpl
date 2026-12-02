package function;

import io.quarkus.funqy.Funq;

// The ONLY class the function author maintains (plus kalf.yaml).
// No pom.xml, no main(), no HTTP server, no pinned versions - and none of
// the managed dependencies: those are merged into the generated pom.xml
// from the runtime's and the extensions' fragments.
public class Function {

    @Funq
    public String @METHOD@(String event) {
        // TODO: handle the @EVENTTYPE@ event
        return "processed @EVENTTYPE@: " + event;
    }
}
