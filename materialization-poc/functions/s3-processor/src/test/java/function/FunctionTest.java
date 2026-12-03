package function;

import static org.junit.jupiter.api.Assertions.assertNotNull;

import org.junit.jupiter.api.Test;

// The function's test - one of the only files the function author
// maintains (kalf.yaml, Function.java, FunctionTest.java). Written once at
// creation, never regenerated. JUnit 5 is part of the runtime's managed
// dependency set - merged into the generated pom.xml, never chosen (or
// pinned) here.
public class FunctionTest {

    @Test
    public void testOnObjectCreated() {
        assertNotNull(new Function().onObjectCreated("test payload"));
    }
}
