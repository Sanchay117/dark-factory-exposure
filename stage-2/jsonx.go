package main

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

// maxDay keeps day arithmetic exact in every integer type the service uses.
const maxDay = 1<<53 - 1

var (
	idPattern      = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
	packagePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	intPattern     = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
)

type object map[string]json.RawMessage

// parseJSON decodes exactly one JSON value from b (no trailing data).
func parseJSON(b []byte) (json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return raw, true
}

func asObject(raw json.RawMessage) (object, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, false
	}
	return object(m), true
}

func asArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var a []json.RawMessage
	if err := json.Unmarshal(raw, &a); err != nil || a == nil {
		return nil, false
	}
	return a, true
}

func asString(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || !utf8.ValidString(s) {
		return "", false
	}
	return s, true
}

// asInt accepts only JSON integers: no fraction, no exponent, no boolean.
func asInt(raw json.RawMessage) (int, bool) {
	raw = bytes.TrimSpace(raw)
	if !intPattern.Match(raw) || len(raw) > 17 {
		return 0, false
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, false
	}
	return int(n), true
}

func isNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// onlyKeys reports whether obj has every key in required and no key outside required and optional.
func (o object) onlyKeys(required []string, optional ...string) bool {
	allowed := make(map[string]bool, len(required)+len(optional))
	for _, k := range required {
		allowed[k] = true
		if _, ok := o[k]; !ok {
			return false
		}
	}
	for _, k := range optional {
		allowed[k] = true
	}
	for k := range o {
		if !allowed[k] {
			return false
		}
	}
	return true
}

func (o object) str(key string) (string, bool) {
	raw, ok := o[key]
	if !ok {
		return "", false
	}
	return asString(raw)
}

func (o object) intIn(key string, lo, hi int) (int, bool) {
	raw, ok := o[key]
	if !ok {
		return 0, false
	}
	n, ok := asInt(raw)
	if !ok || n < lo || n > hi {
		return 0, false
	}
	return n, true
}

func (o object) id(key string) (string, bool) {
	s, ok := o.str(key)
	if !ok || !idPattern.MatchString(s) {
		return "", false
	}
	return s, true
}

var ecosystems = map[string]bool{"plain": true, "wren": true, "heron": true, "crane": true}

// ecosystem reads the optional "ecosystem" field: absent means plain, anything else must be one
// of the four ecosystems.
func (o object) ecosystem() (string, bool) {
	raw, ok := o["ecosystem"]
	if !ok {
		return "plain", true
	}
	s, ok := asString(raw)
	if !ok || !ecosystems[s] {
		return "", false
	}
	return s, true
}

func (o object) pkg(key string) (string, bool) {
	s, ok := o.str(key)
	if !ok || !packagePattern.MatchString(s) {
		return "", false
	}
	return s, true
}

// canonical re-encodes a JSON value with sorted object keys so equal bodies compare equal.
func canonical(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return string(raw)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return string(raw)
	}
	return strings.TrimSpace(buf.String())
}

func marshal(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}
