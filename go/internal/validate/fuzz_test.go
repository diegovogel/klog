package validate

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func leaves(in Input) int {
	n := 0
	for _, e := range in.Entries() {
		if e.Value.Kind == KindMap && e.Value.Map.Len() > 0 {
			n += leaves(*e.Value.Map)
		} else {
			n++
		}
	}
	return n
}

// FuzzInputShape parses arbitrary bodies as a query, a form and JSON: the
// parsers must not panic, must keep to the limits PHP keeps to, and the
// result must survive the session's JSON round trip and validation.
func FuzzInputShape(f *testing.F) {
	var g struct {
		Cases []struct {
			Kind  string `json:"kind"`
			Raw   gstr   `json:"raw"`
			Query gstr   `json:"query"`
		} `json:"cases"`
	}
	loadGoldenLoose(f, "input_shape.json", &g)
	for _, c := range g.Cases {
		if len(c.Raw.s) < 4096 {
			f.Add(c.Raw.s)
		}
	}
	f.Add("a[b][c]=1&a[]=2&a[b]=3")
	f.Add(`{"a":[1,{"b":null}],"c":1e999}`)
	f.Fuzz(func(t *testing.T, raw string) {
		small := Limits{MaxFields: 20, MaxDepth: 4}
		q, _ := ParseQuery(raw, small)
		form, _ := ParseForm([]byte(raw), small)
		js := ParseJSON([]byte(raw))
		if n := leaves(q); n > small.MaxFields {
			t.Fatalf("query kept %d fields", n)
		}
		if n := leaves(form); n > small.MaxFields+1 {
			t.Fatalf("form kept %d fields", n)
		}
		if d := depth(q); d > small.MaxDepth+1 {
			t.Fatalf("query nested %d deep", d)
		}
		if d := depth(form); d > small.MaxDepth+1 {
			t.Fatalf("form nested %d deep", d)
		}
		if d := depth(js); d > jsonMaxDepth {
			t.Fatalf("json nested %d deep", d)
		}
		for _, in := range []Input{q, form, js, Clean(js), Clean(form)} {
			b, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			var back Input
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatalf("%v: %s", err, b)
			}
			b2, err := json.Marshal(back)
			if err != nil || !bytes.Equal(b, b2) {
				t.Fatalf("round trip:\n%s\n%s", b, b2)
			}
			v := New(in)
			v.Clock(time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC))
			for _, k := range in.Keys() {
				if strings.Contains(k, "*") {
					continue // field names are the code's, never a wildcard by accident
				}
				v.Field(k, Required, String, Email, Max(10), URL(), DateFormat("Y-m-d"), Integer, Numeric, Boolean, UUID, BeforeOrEqual("today"))
				v.Field(k+".*", Integer, Min(1), Confirmed, Password(3))
			}
			e := v.Errors()
			_ = Summary(e)
		}
	})
}

// FuzzJSONValuesAtMost: the bound JSONValuesAtMost gives before parsing is
// never below what ParseJSONLimit counts, or the body budget would reserve
// too little for the tree it builds (D71).
func FuzzJSONValuesAtMost(f *testing.F) {
	for _, s := range []string{
		``, `0`, `null`, `"a:b,c[d"`, `[]`, `{}`, `[1,2,[3,{"a":[4]}]]`,
		`{"a":{"b":{"c":[true,false,null]}},"d":"e"}`, `[1,`, `{"a":1,}`, ` [ 1 , 2 ] `,
		// Separators inside strings and escapes, a repeated key, broken lists.
		`{"a\"b":"c\\","d":"\u002c"}`, `{"a":1,"a":2}`, `[[[[[[[[1]]]]]]]]`, `[,,,]`, `[1 2]`, `{"a" 1}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		_, values, _ := ParseJSONLimit(b, 1<<30)
		if bound := JSONValuesAtMost(b); values > bound {
			t.Fatalf("%q counted %d values, bound %d", b, values, bound)
		}
	})
}
