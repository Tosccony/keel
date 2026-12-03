package tomcat

import (
	"path/filepath"
	"testing"
)

// Keel's window asks whether Tomcat is running as soon as it opens, before
// any start has found Java. The start must still run the Java it finds;
// it used to run an empty path and fail with "exec: no command" (issue #6).
func TestStartRunsTheJavaFoundLater(t *testing.T) {
	s := &Server{Home: t.TempDir(), Base: t.TempDir(), Port: 8080}
	if s.Running() {
		t.Fatal("running before any start")
	}
	s.Java = filepath.Join(t.TempDir(), "bin", "java")
	if got := s.process().Path; got != s.Java {
		t.Errorf("the start would run %q, not %q", got, s.Java)
	}
}
