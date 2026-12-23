package xmlutil

import (
	"encoding/json"
	"encoding/xml"
	"strings"
	"testing"

	"github.com/carlmjohnson/be"
)

func TestIsEmpty(t *testing.T) {
	type bytesType []byte
	type element struct {
		XMLName xml.Name `xml:"configuration"`
		Name    string   `xml:"name,omitempty"`
	}
	var noBytes []byte
	var noStruct *struct{}

	for _, tc := range []struct {
		name    string
		payload any
		want    bool
	}{
		{"nil", nil, true},
		{"nil pointer", noStruct, true},
		{"nil bytes", noBytes, true},
		{"no string", "", true},
		{"white space", " \n\t", true},
		{"white space in bytes", []byte(" \n"), true},
		{"an empty element", "<configuration/>", true},
		{"an empty element, written out", "<configuration></configuration>", true},
		{"an empty element with white space", " <configuration>\n</configuration>\n", true},
		{"an empty element in a namespace", `<configuration xmlns="urn:x"/>`, true},
		{"a comment", "<!-- nothing to see -->", true},
		{"an XML declaration", `<?xml version="1.0"?>`, true},
		{"a byte order mark", "\uFEFF", true},
		{"an empty element in a file", "\uFEFF<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!-- none -->\n<configuration/>\n", true},
		{"no bytes of another type", bytesType(nil), true},
		{"an empty slice", []element{}, true},
		{"a slice of a nil pointer", []*element{nil}, true},
		{"a value with nothing in it", element{}, true},
		{"a value with something in it", element{Name: "x"}, false},
		{"bytes of another type", bytesType("<a>text</a>"), false},
		{"an element with something in it", "<configuration><system/></configuration>", false},
		{"an element with text in it", "<a>text</a>", false},
		{"two elements", "<a/><b/>", false},
		{"text format", "system { host-name router1; }", false},
		{"set commands", "set system host-name router1", false},
		{"a value that cannot be encoded", struct{}{}, false},
		{"a pointer to one", &struct{}{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be.Equal(t, tc.want, IsEmpty(tc.payload))
		})
	}
}

func TestValidNCName(t *testing.T) {
	for name, want := range map[string]bool{
		"running":   true,
		"_x":        true,
		"a-b.c_d9":  true,
		"":          false,
		"9lives":    false,
		"-a":        false,
		"a b":       false,
		`a="1"><b`:  false,
		"xmlns:foo": false,
		"é":         false,
	} {
		be.Equal(t, want, ValidNCName(name))
	}
}

func TestEncodePayload(t *testing.T) {
	type item struct {
		XMLName xml.Name `xml:"item"`
		Name    string   `xml:"name"`
	}

	for name, tc := range map[string]struct {
		payload any
		want    string
	}{
		"nil":    {nil, `<wrap></wrap>`},
		"string": {`<a/>`, `<wrap><a/></wrap>`},
		"bytes":  {[]byte(`<b/>`), `<wrap><b/></wrap>`},
		"struct": {item{Name: "x"}, `<wrap><item><name>x</name></item></wrap>`},
		// a named type of bytes, like netconf.RawXML, is literal too
		"raw":  {json.RawMessage(`<c/>`), `<wrap><c/></wrap>`},
		"file": {"\uFEFF<?xml version=\"1.0\" encoding='utf-8'?>\n<a/>", "<wrap>\n<a/></wrap>"},
		"other encoding": {`<?xml version="1.0" encoding="ISO-8859-1"?><a/>`,
			`<wrap><?xml version="1.0" encoding="ISO-8859-1"?><a/></wrap>`},
		"other instruction": {`<?xml-stylesheet href="x"?><a/>`, `<wrap><?xml-stylesheet href="x"?><a/></wrap>`},
	} {
		t.Run(name, func(t *testing.T) {
			var sb strings.Builder
			e := xml.NewEncoder(&sb)
			be.NilErr(t, EncodePayload(e, xml.StartElement{Name: xml.Name{Local: "wrap"}}, tc.payload))
			be.NilErr(t, e.Flush())
			be.Equal(t, tc.want, sb.String())
		})
	}
}
