package archive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MarshalCanonical serializes v as deterministic 2-space indented UTF-8 JSON with LF endings,
// HTML escaping disabled, and a single trailing newline.
func MarshalCanonical(v any) ([]byte, error) {
	return marshalWithExtra(v, nil)
}

// MarshalCanonicalWithExtra merges preserved unknown top-level fields deterministically in sorted order.
func MarshalCanonicalWithExtra(v any, extra map[string]json.RawMessage) ([]byte, error) {
	return marshalWithExtra(v, extra)
}

func marshalWithExtra(v any, extra map[string]json.RawMessage) ([]byte, error) {
	if len(extra) == 0 {
		return encodeCanonical(v)
	}
	base, err := encodeCanonical(v)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(base, &obj); err != nil {
		return nil, err
	}
	for k, raw := range extra {
		if _, exists := obj[k]; exists {
			return nil, fmt.Errorf("%w: extra field %q collides with known field", ErrValidation, k)
		}
		if err := validateJSONSyntaxAndDupKeys(raw); err != nil {
			return nil, fmt.Errorf("extra field %q: %w", k, err)
		}
		obj[k] = raw
	}
	return encodeCanonical(obj)
}

func encodeCanonical(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if !utf8.Valid(out) {
		return nil, ErrInvalidUTF8
	}
	return out, nil
}

// ValidateJSONStrict validates UTF-8, rejects lone UTF-16 surrogate escapes,
// rejects duplicate object keys recursively, and rejects trailing tokens.
func ValidateJSONStrict(raw []byte) error {
	if !utf8.Valid(raw) {
		return ErrInvalidUTF8
	}
	if err := rejectLoneSurrogates(raw); err != nil {
		return err
	}
	return validateJSONSyntaxAndDupKeys(raw)
}

// DecodeJSONStrict validates raw JSON with ValidateJSONStrict (supporting arrays,
// objects, or primitives) and decodes into dst using json.Number for numeric precision.
func DecodeJSONStrict(raw []byte, dst any) error {
	if err := ValidateJSONStrict(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	if tok, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%w: trailing token %v", ErrInvalidJSON, tok)
	}
	return nil
}

// DecodeStrict validates UTF-8 (including rejecting lone UTF-16 surrogate escapes), rejects
// duplicate keys at every object depth, rejects trailing tokens, rejects case-insensitive
// collisions against known struct fields, decodes known fields into dst, and returns unknown
// top-level raw fields.
func DecodeStrict(raw []byte, dst any) (map[string]json.RawMessage, error) {
	if err := ValidateJSONStrict(raw); err != nil {
		return nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	if top == nil {
		return nil, fmt.Errorf("%w: expected JSON object", ErrInvalidJSON)
	}

	known := KnownStructJSONKeys(reflect.TypeOf(dst))
	var extra map[string]json.RawMessage
	for k, v := range top {
		if _, isExact := known[k]; isExact {
			continue
		}
		for knownKey := range known {
			if strings.EqualFold(k, knownKey) {
				return nil, fmt.Errorf("%w: unexpected casing or Unicode fold for key %q (expected %q)", ErrValidation, k, knownKey)
			}
		}
		if extra == nil {
			extra = make(map[string]json.RawMessage)
		}
		extra[k] = append(json.RawMessage(nil), v...)
	}

	if err := checkNestedCaseCollisions(raw, reflect.TypeOf(dst), "$"); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	return extra, nil
}

func structJSONFieldTypes(t reflect.Type) map[string]reflect.Type {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	fields := make(map[string]reflect.Type, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name != "" {
			fields[name] = f.Type
		}
	}
	return fields
}

func checkNestedCaseCollisions(raw json.RawMessage, t reflect.Type, path string) error {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		if trimmed[0] != '{' {
			return nil
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil
		}
		fields := structJSONFieldTypes(t)
		for k, v := range obj {
			if ft, exact := fields[k]; exact {
				if err := checkNestedCaseCollisions(v, ft, path+"."+k); err != nil {
					return err
				}
				continue
			}
			for exactName := range fields {
				if strings.EqualFold(k, exactName) {
					return fmt.Errorf("%w: unexpected casing or Unicode fold for key %s.%s (expected %q)", ErrValidation, path, k, exactName)
				}
			}
		}
	case reflect.Map:
		if t.Elem().Kind() == reflect.Interface || trimmed[0] != '{' {
			return nil
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil
		}
		for k, v := range obj {
			if err := checkNestedCaseCollisions(v, t.Elem(), path+"."+k); err != nil {
				return err
			}
		}
	case reflect.Slice:
		if trimmed[0] != '[' {
			return nil
		}
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil
		}
		for i, item := range items {
			if err := checkNestedCaseCollisions(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// CheckAdditivePreservationForType fails closed if existingRaw carries any top-level or nested
// unknown object key not present in candidateRaw. Known optional struct fields may be omitted.
func CheckAdditivePreservationForType(existingRaw, candidateRaw []byte, typ reflect.Type) error {
	if !utf8.Valid(existingRaw) || !utf8.Valid(candidateRaw) {
		return ErrInvalidUTF8
	}
	var dropped []string
	if err := checkAdditiveRecursive("", existingRaw, candidateRaw, typ, &dropped); err != nil {
		return err
	}
	if len(dropped) > 0 {
		sort.Strings(dropped)
		return fmt.Errorf("%w: %v", ErrAdditiveFieldLoss, dropped)
	}
	return nil
}

// CheckAdditivePreservation fails closed if existingRaw carries any top-level key
// that is not present in candidateRaw. Known schema keys listed in knownKeys are excluded.
func CheckAdditivePreservation(existingRaw, candidateRaw []byte, knownKeys map[string]bool) error {
	if !utf8.Valid(existingRaw) || !utf8.Valid(candidateRaw) {
		return ErrInvalidUTF8
	}
	var oldObj, newObj map[string]json.RawMessage
	if err := json.Unmarshal(existingRaw, &oldObj); err != nil {
		return fmt.Errorf("%w: existing object: %v", ErrInvalidJSON, err)
	}
	if err := json.Unmarshal(candidateRaw, &newObj); err != nil {
		return fmt.Errorf("%w: candidate object: %v", ErrInvalidJSON, err)
	}
	var dropped []string
	for k := range oldObj {
		if knownKeys[k] {
			continue
		}
		if _, ok := newObj[k]; !ok {
			dropped = append(dropped, k)
		}
	}
	if len(dropped) > 0 {
		sort.Strings(dropped)
		return fmt.Errorf("%w: %v", ErrAdditiveFieldLoss, dropped)
	}
	return nil
}

// CheckRequiredKeys verifies that raw JSON object contains every key listed in required.
// Keys in nonNull must also have a non-null JSON value.
func CheckRequiredKeys(raw []byte, required []string, nonNull []string) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	for _, k := range required {
		if _, ok := top[k]; !ok {
			return fmt.Errorf("%w: missing required field %q", ErrValidation, k)
		}
	}
	for _, k := range nonNull {
		if v, ok := top[k]; ok && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return fmt.Errorf("%w: field %q must not be null", ErrValidation, k)
		}
	}
	return nil
}

func checkAdditiveRecursive(prefix string, oldRaw, newRaw json.RawMessage, typ reflect.Type, dropped *[]string) error {
	for typ.Kind() == reflect.Ptr {
		typ = typ.Elem()
	}
	oldTrim := bytes.TrimSpace(oldRaw)
	newTrim := bytes.TrimSpace(newRaw)
	if len(oldTrim) == 0 || len(newTrim) == 0 {
		return nil
	}
	joinKey := func(k string) string {
		if prefix == "" {
			return k
		}
		return prefix + "." + k
	}

	if typ.Kind() == reflect.Slice {
		if oldTrim[0] != '[' || newTrim[0] != '[' || typ.Elem().Kind() != reflect.Struct {
			return nil
		}
		var oldItems, newItems []json.RawMessage
		if json.Unmarshal(oldTrim, &oldItems) != nil || json.Unmarshal(newTrim, &newItems) != nil {
			return nil
		}
		keyField := sliceIdentityKey(typ.Elem())
		if keyField == "" {
			return nil
		}
		newByKey := make(map[string]json.RawMessage, len(newItems))
		for _, ni := range newItems {
			if id, ok := extractStringKey(ni, keyField); ok {
				newByKey[id] = ni
			}
		}
		for _, oi := range oldItems {
			id, ok := extractStringKey(oi, keyField)
			if !ok {
				continue
			}
			if ni, found := newByKey[id]; found {
				if err := checkAdditiveRecursive(fmt.Sprintf("%s[%s=%s]", prefix, keyField, id), oi, ni, typ.Elem(), dropped); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if oldTrim[0] != '{' || newTrim[0] != '{' {
		return nil
	}
	var oldMap, newMap map[string]json.RawMessage
	if err := json.Unmarshal(oldTrim, &oldMap); err != nil {
		return fmt.Errorf("%w: existing object: %v", ErrInvalidJSON, err)
	}
	if err := json.Unmarshal(newTrim, &newMap); err != nil {
		return fmt.Errorf("%w: candidate object: %v", ErrInvalidJSON, err)
	}

	switch typ.Kind() {
	case reflect.Struct:
		fields := structJSONFieldTypes(typ)
		for k, ov := range oldMap {
			ft, isKnown := fields[k]
			nv, inNew := newMap[k]
			if !isKnown {
				if !inNew {
					*dropped = append(*dropped, joinKey(k))
				}
				continue
			}
			if inNew {
				if err := checkAdditiveRecursive(joinKey(k), ov, nv, ft, dropped); err != nil {
					return err
				}
			} else {
				// Optional known struct omitted: fail if old value carried any unknown additive keys.
				collectUnknownKeys(joinKey(k), ov, ft, dropped)
			}
		}
	case reflect.Map:
		if typ.Elem().Kind() == reflect.Interface {
			return nil
		}
		for k, ov := range oldMap {
			nv, inNew := newMap[k]
			if !inNew {
				*dropped = append(*dropped, joinKey(k))
				continue
			}
			if err := checkAdditiveRecursive(joinKey(k), ov, nv, typ.Elem(), dropped); err != nil {
				return err
			}
		}
	}
	return nil
}

func sliceIdentityKey(elemType reflect.Type) string {
	fields := structJSONFieldTypes(elemType)
	if _, ok := fields["path"]; ok {
		return "path"
	}
	if _, ok := fields["id"]; ok {
		return "id"
	}
	return ""
}

func extractStringKey(raw json.RawMessage, key string) (string, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return "", false
	}
	v, ok := m[key]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return "", false
	}
	return s, true
}

func collectUnknownKeys(prefix string, raw json.RawMessage, typ reflect.Type, dropped *[]string) {
	for typ.Kind() == reflect.Ptr {
		typ = typ.Elem()
	}
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || trim[0] != '{' || typ.Kind() != reflect.Struct {
		return
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(trim, &m) != nil {
		return
	}
	fields := structJSONFieldTypes(typ)
	for k, v := range m {
		ft, ok := fields[k]
		if !ok {
			*dropped = append(*dropped, prefix+"."+k)
			continue
		}
		collectUnknownKeys(prefix+"."+k, v, ft, dropped)
	}
}

// DecodeRawTopLevel validates UTF-8 and duplicate keys and returns the top-level JSON object map.
func DecodeRawTopLevel(raw []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, ErrInvalidUTF8
	}
	if err := rejectLoneSurrogates(raw); err != nil {
		return nil, err
	}
	if err := validateJSONSyntaxAndDupKeys(raw); err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	if obj == nil {
		return nil, fmt.Errorf("%w: expected JSON object", ErrInvalidJSON)
	}
	return obj, nil
}

// rejectLoneSurrogates scans JSON string literals and rejects unpaired UTF-16 surrogate escapes.
func rejectLoneSurrogates(raw []byte) error {
	inStr := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !inStr {
			if c == '"' {
				inStr = true
			}
			continue
		}
		if c == '"' {
			inStr = false
			continue
		}
		if c != '\\' {
			continue
		}
		if i+1 >= len(raw) {
			return fmt.Errorf("%w: trailing backslash escape", ErrInvalidJSON)
		}
		next := raw[i+1]
		if next != 'u' {
			i++
			continue
		}
		if i+6 > len(raw) {
			return fmt.Errorf("%w: truncated \\u escape", ErrInvalidJSON)
		}
		code, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
		if err != nil {
			return fmt.Errorf("%w: invalid \\u escape", ErrInvalidJSON)
		}
		if code >= 0xD800 && code <= 0xDBFF {
			// High surrogate must be immediately followed by a low surrogate \uDC00-\uDFFF.
			if i+12 > len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return fmt.Errorf("%w: lone high UTF-16 surrogate \\u%04X", ErrInvalidUTF8, code)
			}
			low, err := strconv.ParseUint(string(raw[i+8:i+12]), 16, 16)
			if err != nil || low < 0xDC00 || low > 0xDFFF {
				return fmt.Errorf("%w: unpaired high UTF-16 surrogate \\u%04X", ErrInvalidUTF8, code)
			}
			i += 11
			continue
		}
		if code >= 0xDC00 && code <= 0xDFFF {
			return fmt.Errorf("%w: lone low UTF-16 surrogate \\u%04X", ErrInvalidUTF8, code)
		}
		i += 5
	}
	return nil
}

func validateJSONSyntaxAndDupKeys(raw []byte) error {
	if !utf8.Valid(raw) {
		return ErrInvalidUTF8
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walkJSONValue(dec, "$"); err != nil {
		return err
	}
	tok, err := dec.Token()
	if err != io.EOF {
		return fmt.Errorf("%w: trailing token %v", ErrInvalidJSON, tok)
	}
	return nil
}

func walkJSONValue(dec *json.Decoder, jsonPath string) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w at %s: %v", ErrInvalidJSON, jsonPath, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%w at %s: %v", ErrInvalidJSON, jsonPath, err)
			}
			key, ok := keyTok.(string)
			if !ok {
				return fmt.Errorf("%w at %s: non-string object key", ErrInvalidJSON, jsonPath)
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("%w at %s.%s", ErrDuplicateKey, jsonPath, key)
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(dec, jsonPath+"."+key); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return fmt.Errorf("%w at %s: expected '}'", ErrInvalidJSON, jsonPath)
		}
	case '[':
		for i := 0; dec.More(); i++ {
			if err := walkJSONValue(dec, fmt.Sprintf("%s[%d]", jsonPath, i)); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return fmt.Errorf("%w at %s: expected ']'", ErrInvalidJSON, jsonPath)
		}
	default:
		return fmt.Errorf("%w at %s: unexpected delimiter %q", ErrInvalidJSON, jsonPath, delim)
	}
	return nil
}
