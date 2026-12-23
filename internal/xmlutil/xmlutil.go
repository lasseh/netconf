// Package xmlutil holds the XML encoding helpers shared by the packages of
// this module.
package xmlutil

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"reflect"
)

// ValidNCName reports whether s is a valid XML NCName as far as this module
// needs it: it starts with an ASCII letter or '_' and continues with ASCII
// letters, digits, '-', '_' or '.'.  encoding/xml writes element and
// attribute names verbatim, so names from callers are checked with this.
func ValidNCName(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
		if !letter && (i == 0 || (c < '0' || c > '9') && c != '-' && c != '.') {
			return false
		}
	}
	return true
}

// literal returns the XML that payload holds as it is: a string, or bytes of
// any type, such as a netconf.RawXML.
func literal(payload any) (raw []byte, ok bool) {
	if s, ok := payload.(string); ok {
		return []byte(s), true
	}
	v := reflect.ValueOf(payload)
	if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
		return v.Bytes(), true
	}
	return nil, false
}

var byteOrderMark = []byte("\uFEFF")

// withoutDeclaration returns raw without the byte order mark and the XML
// declaration in front of it: a file has them, and an element inside another
// cannot.  A declaration that names an encoding other than UTF-8 stays, for
// the device to refuse.
func withoutDeclaration(raw []byte) []byte {
	raw = bytes.TrimPrefix(raw, byteOrderMark)
	decl, rest, ok := bytes.Cut(raw, []byte("?>"))
	decl = bytes.ToLower(bytes.TrimSpace(decl))
	if !ok || !bytes.HasPrefix(decl, []byte("<?xml ")) ||
		bytes.Contains(decl, []byte("encoding")) && !bytes.Contains(decl, []byte("utf-8")) {
		return raw
	}
	return rest
}

// EncodePayload writes start, the payload v and the matching end element.
// A string or []byte payload is literal XML, and goes out without an XML
// declaration in front; any other value is marshaled as a child element the
// way encoding/xml would marshal it on its own.  A nil payload leaves the
// element empty.
func EncodePayload(e *xml.Encoder, start xml.StartElement, v any) error {
	if v == nil {
		return e.EncodeElement(struct{}{}, start)
	}
	if raw, ok := literal(v); ok {
		return e.EncodeElement(struct {
			Inner []byte `xml:",innerxml"`
		}{withoutDeclaration(raw)}, start)
	}

	if err := e.EncodeToken(start); err != nil {
		return err
	}
	if err := e.Encode(v); err != nil {
		return err
	}
	return e.EncodeToken(start.End())
}

// IsEmpty reports whether payload holds no configuration: what EncodePayload
// writes for it is nothing but white space, comments and an XML declaration,
// or one element with nothing else in it.
func IsEmpty(payload any) bool {
	if payload == nil {
		return true
	}
	raw, ok := literal(payload)
	if !ok {
		var err error
		if raw, err = xml.Marshal(payload); err != nil {
			return false // what encodes it says why
		}
	}
	raw = bytes.TrimPrefix(raw, byteOrderMark)

	// what is not XML, such as text or set commands, has something in it
	seen := false
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return true
		}
		if err != nil {
			return false
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if seen {
				return false
			}
			seen = true
		case xml.CharData:
			if len(bytes.TrimSpace(tok)) > 0 {
				return false
			}
		}
	}
}
