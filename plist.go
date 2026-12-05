package main

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

const plistDate = "2006-01-02T15:04:05Z"

// orderedDict is a dict whose keys are written in the given order.
type orderedDict []kv

type kv struct {
	Key   string
	Value any
}

// encodePlist writes v as an XML property list, formatted like RAID Admin's.
func encodePlist(v any) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist SYSTEM "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	encodeValue(&b, v, 0)
	b.WriteString("</plist>\n")
	return b.Bytes()
}

func encodeValue(b *bytes.Buffer, v any, depth int) {
	indent := strings.Repeat("\t", depth)
	b.WriteString(indent)
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		od := make(orderedDict, len(keys))
		for i, k := range keys {
			od[i] = kv{k, t[k]}
		}
		b.Truncate(b.Len() - len(indent))
		encodeValue(b, od, depth)
	case orderedDict:
		if len(t) == 0 {
			b.WriteString("<dict/>\n")
			return
		}
		b.WriteString("<dict>\n")
		for _, e := range t {
			b.WriteString(indent + "\t<key>")
			xml.EscapeText(b, []byte(e.Key))
			b.WriteString("</key>\n")
			encodeValue(b, e.Value, depth+1)
		}
		b.WriteString(indent + "</dict>\n")
	case []any:
		b.WriteString("<array>\n")
		for _, e := range t {
			encodeValue(b, e, depth+1)
		}
		b.WriteString(indent + "</array>\n")
	case string:
		b.WriteString("<string>")
		xml.EscapeText(b, []byte(t))
		b.WriteString("</string>\n")
	case int:
		fmt.Fprintf(b, "<integer>%d</integer>\n", t)
	case bool:
		if t {
			b.WriteString("<true/>\n")
		} else {
			b.WriteString("<false/>\n")
		}
	case time.Time:
		fmt.Fprintf(b, "<date>%s</date>\n", t.UTC().Format(plistDate))
	case []byte:
		fmt.Fprintf(b, "<data>%s</data>\n", base64.StdEncoding.EncodeToString(t))
	default:
		panic(fmt.Sprintf("plist: unsupported type %T", v))
	}
}

// decodePlist parses an XML property list into maps, slices and scalars.
func decodePlist(r io.Reader) (any, error) {
	d := xml.NewDecoder(r)
	// The DOCTYPE and any odd charset labels are ignored.
	d.Strict = false
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "plist" {
			for {
				tok, err := d.Token()
				if err != nil {
					return nil, err
				}
				if se, ok := tok.(xml.StartElement); ok {
					return decodeElement(d, se)
				}
			}
		}
	}
}

func decodeElement(d *xml.Decoder, se xml.StartElement) (any, error) {
	switch se.Name.Local {
	case "dict":
		m := map[string]any{}
		var key string
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "key" {
					key, err = charData(d)
					if err != nil {
						return nil, err
					}
					continue
				}
				v, err := decodeElement(d, t)
				if err != nil {
					return nil, err
				}
				m[key] = v
			case xml.EndElement:
				return m, nil
			}
		}
	case "array":
		a := []any{}
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				v, err := decodeElement(d, t)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			case xml.EndElement:
				return a, nil
			}
		}
	case "true", "false":
		if err := d.Skip(); err != nil {
			return nil, err
		}
		return se.Name.Local == "true", nil
	}

	s, err := charData(d)
	if err != nil {
		return nil, err
	}
	switch se.Name.Local {
	case "string":
		return s, nil
	case "integer":
		return strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	case "real":
		return strconv.ParseFloat(strings.TrimSpace(s), 64)
	case "date":
		return time.Parse(plistDate, strings.TrimSpace(s))
	case "data":
		return base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
	}
	return nil, fmt.Errorf("plist: unknown element <%s>", se.Name.Local)
}

// charData reads text up to the current element's end tag.
func charData(d *xml.Decoder) (string, error) {
	var sb strings.Builder
	for {
		tok, err := d.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			sb.Write(t)
		case xml.EndElement:
			return sb.String(), nil
		}
	}
}

// Accessors that tolerate missing keys and type mismatches.

func dict(v any, keys ...string) map[string]any {
	for _, k := range keys {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	m, _ := v.(map[string]any)
	return m
}

func list(v any) []any {
	a, _ := v.([]any)
	return a
}

func str(m map[string]any, k string) string {
	switch t := m[k].(type) {
	case string:
		return t
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

func num(m map[string]any, k string) int64 {
	switch t := m[k].(type) {
	case int64:
		return t
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	}
	return -1
}

func truthy(m map[string]any, k string) bool {
	switch t := m[k].(type) {
	case bool:
		return t
	case int64:
		return t != 0
	case string:
		return t == "true" || t == "1" || t == "on"
	}
	return false
}
