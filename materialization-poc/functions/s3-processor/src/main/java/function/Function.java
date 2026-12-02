package function;

import io.quarkus.funqy.Funq;

// The ONLY files the function author maintains: kalf.yaml + this class.
// Note: no pom.xml, no main(), no HTTP server - and no copy of the AWS
// dependencies: the aws extension's fragment image contributes them,
// merged into the generated pom.xml by the base runtime's /bin/materialize.
public class Function {

    @Funq
    public String onObjectCreated(String event) {
        return "s3 processor got: " + event;
    }
}
