package archive

import (
	"bytes"
	"embed"
	"fmt"
	"reflect"
	"strings"
)

//go:embed schemas/1/manifest.json schemas/1/record.json
var embeddedSchemasFS embed.FS

// EmbeddedSchemas returns a fresh map of schema archive paths to canonical schema bytes.
func EmbeddedSchemas() map[string][]byte {
	out := make(map[string][]byte, 2)
	for _, p := range []string{SchemaManifestPath, SchemaRecordPath} {
		data, err := embeddedSchemasFS.ReadFile(p)
		if err != nil {
			panic("missing embedded schema " + p + ": " + err.Error())
		}
		out[p] = data
	}
	return out
}

// VerifySchemaFile ensures an archive's schema file matches the embedded v1 schema byte-for-byte.
func VerifySchemaFile(path string, content []byte) error {
	expected, ok := EmbeddedSchemas()[path]
	if !ok {
		return fmt.Errorf("%w: unexpected schema path %q", ErrValidation, path)
	}
	if !bytes.Equal(content, expected) {
		return fmt.Errorf("%w: schema file %q does not match embedded v1 definition", ErrValidation, path)
	}
	return nil
}

// KnownStructJSONKeys returns the set of top-level JSON field names declared on a struct type.
func KnownStructJSONKeys(t reflect.Type) map[string]bool {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	keys := make(map[string]bool)
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name != "" {
			keys[name] = true
		}
	}
	return keys
}
