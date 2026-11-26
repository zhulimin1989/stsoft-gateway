package bindingspec

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNoStaticProviderCapsDependency(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	internalRoot := filepath.Join(repoRoot, "internal")
	forbiddenName := "provider" + "caps"
	forbiddenImport := "internal/" + forbiddenName

	err := filepath.WalkDir(internalRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == forbiddenName {
				t.Fatalf("static provider capability package must not exist: %s", path)
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), forbiddenImport) {
			t.Fatalf("static provider capability import path found in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
