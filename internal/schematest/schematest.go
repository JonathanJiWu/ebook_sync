// Package schematest validates documents against docs/schemas in tests.
package schematest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

var (
	once     sync.Once
	compiled map[string]*jsonschema.Schema
	loadErr  error
)

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", os.ErrNotExist
		}
		dir = parent
	}
}

func load() {
	root, err := repoRoot()
	if err != nil {
		loadErr = err
		return
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	ids := map[string]string{}
	for _, name := range []string{"common", "library-manifest", "book-revision"} {
		raw, err := os.ReadFile(filepath.Join(root, "docs", "schemas", name+".schema.json"))
		if err != nil {
			loadErr = err
			return
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			loadErr = err
			return
		}
		id, _ := doc.(map[string]any)["$id"].(string)
		ids[name] = id
		if err := c.AddResource(id, doc); err != nil {
			loadErr = err
			return
		}
	}
	compiled = map[string]*jsonschema.Schema{}
	for _, name := range []string{"library-manifest", "book-revision"} {
		s, err := c.Compile(ids[name])
		if err != nil {
			loadErr = err
			return
		}
		compiled[name] = s
	}
}

// Validate checks v (any JSON-marshalable value) against a schema
// ("book-revision" or "library-manifest").
func Validate(t testing.TB, schema string, v any) {
	t.Helper()
	once.Do(load)
	if loadErr != nil {
		t.Fatalf("load schemas: %v", loadErr)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := compiled[schema].Validate(doc); err != nil {
		t.Errorf("%s does not validate: %v\n%s", schema, err, raw)
	}
}
