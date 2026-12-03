package function;

import io.quarkus.funqy.Funq;

// The ONLY class the function author maintains (plus kalf.yaml).
// No pom.xml, no main(), no HTTP server, no pinned versions - and none of
// the managed dependencies: those are merged into the generated pom.xml
// from the runtime's and the extensions' fragments.
//
// One @Funq method per eventtype (the typed interface); each is
// dispatched on the CloudEvents `type` value. New eventtypes are added
// by editing kalf.yaml and writing the method yourself - nothing ever
// rewrites this file.
public class Function {

@METHODS@}
