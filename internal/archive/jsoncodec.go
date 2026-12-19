package archive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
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

// DecodeStrict validates UTF-8 and rejects duplicate keys at every object depth plus trailing tokens,
// then decodes known fields into dst and returns unknown top-level raw fields.
func DecodeStrict(raw []byte, dst any) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, ErrInvalidUTF8
	}
	if err := validateJSONSyntaxAndDupKeys(raw); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	known := KnownStructJSONKeys(reflect.TypeOf(dst))
	var extra map[string]json.RawMessage
	for k, v := range top {
		if !known[k] {
			if extra == nil {
				extra = make(map[string]json.RawMessage)
			}
			extra[k] = append(json.RawMessage(nil), v...)
		}
	}
	return extra, nil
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

// DecodeRawTopLevel validates UTF-8 and duplicate keys and returns the top-level JSON object map.
func DecodeRawTopLevel(raw []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, ErrInvalidUTF8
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
