package validate

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestErrors_KeepOrderAndDedupe(t *testing.T) {
	var e Errors
	if !e.Empty() || e.Has("a") || e.First("a") != "" {
		t.Fatal("zero Errors is not empty")
	}
	e.Add("z", "first")
	e.Add("a", "second")
	e.Add("z", "third")
	e.Add("z", "first")
	if got := strings.Join(e.Keys(), ","); got != "z,a" {
		t.Errorf("keys %q", got)
	}
	if got := strings.Join(e.All(), "|"); got != "first|third|second" {
		t.Errorf("all %q", got)
	}
	if e.First("z") != "first" || len(e.Get("z")) != 2 || !e.Has("a") {
		t.Errorf("lookups wrong: %v", e.Get("z"))
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"z":["first","third"],"a":["second"]}` {
		t.Errorf("json %s", b)
	}
	var back Errors
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if b2, _ := json.Marshal(back); string(b2) != string(b) {
		t.Errorf("round trip %s", b2)
	}
	// An Encoder without HTML escaping keeps <, > and & as they are
	// (json.Marshal escapes a Marshaler's output again).
	var h Errors
	h.Add("x", "a <b> & c")
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(h); err != nil || buf.String() != `{"x":["a <b> & c"]}`+"\n" {
		t.Errorf("escaped: %s", buf.String())
	}
	if err := json.Unmarshal([]byte(`[1]`), &back); err == nil {
		t.Error("an array decoded as errors")
	}
}

func TestSummary(t *testing.T) {
	var e Errors
	if got := Summary(e); got != "The given data was invalid." {
		t.Errorf("empty: %q", got)
	}
	e.Add("a", "One.")
	if got := Summary(e); got != "One." {
		t.Errorf("one: %q", got)
	}
	e.Add("a", "Two.")
	if got := Summary(e); got != "One. (and 1 more error)" {
		t.Errorf("two: %q", got)
	}
	e.Add("b", "Three.")
	if got := Summary(e); got != "One. (and 2 more errors)" {
		t.Errorf("three: %q", got)
	}
}

func TestOverrideMethod(t *testing.T) {
	yes := map[string]string{"PATCH": "PATCH", "put": "PUT", "DELETE": "DELETE", " patch ": "PATCH", " Delete　": "DELETE"}
	for in, want := range yes {
		if got, ok := OverrideMethod(StringValue(in)); !ok || got != want {
			t.Errorf("%q: %q, %v", in, got, ok)
		}
	}
	m := Input{}
	m.Set("0", StringValue("PATCH"))
	no := []Value{StringValue("GET"), StringValue("POST"), StringValue("HEAD"), StringValue(""), StringValue("PATCHX"),
		StringValue("ṗatch"), {}, {Kind: KindBool, Bool: true}, {Kind: KindNumber, Str: "1"}, MapValue(m)}
	for _, v := range no {
		if got, ok := OverrideMethod(v); ok {
			t.Errorf("%+v overrode to %q", v, got)
		}
	}
}

func TestInput_GetAndFilled(t *testing.T) {
	in, err := ParseQuery("a[b][c]=1&a[b][d]=%20&x.y=2&e=&l[]=p&l[]=q", DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	in = Clean(in)
	if s, ok := in.String("a.b.c"); !ok || s != "1" {
		t.Errorf("a.b.c = %q, %v", s, ok)
	}
	if s, _ := in.String("x_y"); s != "2" {
		t.Errorf("x_y = %q", s)
	}
	if !in.Has("e") || in.Filled("e") || in.Filled("a.b.d") || !in.Filled("a.b") || in.Has("nope") {
		t.Error("Has or Filled wrong")
	}
	if s, _ := in.String("l.1"); s != "q" {
		t.Errorf("l.1 = %q", s)
	}
	rest := in.Except("a.b.c", "l")
	if rest.Has("a.b.c") || !rest.Has("a.b") || rest.Has("l") || !in.Has("a.b.c") {
		t.Error("Except wrong, or changed its receiver")
	}
	base, _ := ParseQuery("e=q&z=1", DefaultLimits)
	merged := in.MergeUnder(base)
	if v, _ := merged.Get("e"); v.Kind != KindNull {
		t.Errorf("the body's e lost to the query's: %+v", v)
	}
	if got := strings.Join(merged.Keys(), ","); got != "a,x_y,e,l,z" {
		t.Errorf("merged keys %q", got)
	}
}

func TestInput_JSONRoundTrip(t *testing.T) {
	var in Input
	in.Set("s", StringValue("text"))
	in.Set("bad", StringValue("\xff\xfe"))
	in.Set("\xffkey", StringValue("v"))
	in.Set("n", Value{Kind: KindNumber, Str: "1.5"})
	in.Set("b", Value{Kind: KindBool, Bool: true})
	in.Set("null", Value{})
	sub := Input{}
	sub.Set("0", StringValue("x"))
	in.Set("m", MapValue(sub))
	in.Set("f", Value{Kind: KindFile, File: &UploadedFile{Field: "f", ClientName: "a.png", ClientType: "image/png", Size: 3, Type: "image/png", Err: errors.New("x")}})
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var back Input
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(back)
	if string(b) != string(b2) {
		t.Errorf("round trip:\n%s\n%s", b, b2)
	}
	if s, _ := back.String("bad"); s != "\xff\xfe" {
		t.Errorf("bytes lost: %q", s)
	}
}

func TestValidator_RulesNotInForms(t *testing.T) {
	in, _ := ParseQuery("a=2026-01-15&b=15/01/2026&c=abc&d=&e=x&n=5&u=0D6F7B3E-1C2A-4B5D-8E9F-0A1B2C3D4E5F&r=ab1", DefaultLimits)
	v := New(Clean(in))
	v.Clock(time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC))
	v.Field("a", DateFormat("Y-m-d"), Before("tomorrow"), After("yesterday"))
	v.Field("b", DateFormat("Y-m-d"))
	v.Field("c", RequiredWith("e"), Numeric, Between(5, 6))
	v.Field("d", RequiredWith("e"))
	v.Field("n", Numeric, Size(5), Between(1, 4))
	v.Field("u", UUID)
	v.Field("r", Regex(regexpMust(`^[a-z]+$`)), Bail, Integer, Array)
	v.Field("missing", Bail, Required, String)
	v.Attributes(map[string]string{"n": "number"})
	got, _ := json.Marshal(v.Errors())
	want := `{"b":["The b field must match the format Y-m-d."],` +
		`"c":["The c field must be a number.","The c field must be between 5 and 6."],` +
		`"d":["The d field is required when e is present."],` +
		`"n":["The number field must be between 1 and 4."],` +
		`"r":["The r field format is invalid."],` +
		`"missing":["The missing field is required."]}`
	if string(got) != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

func regexpMust(p string) *regexp.Regexp { return regexp.MustCompile(p) }

func TestErrors_UnmarshalOtherForms(t *testing.T) {
	var e Errors
	if err := json.Unmarshal([]byte(`[["b",["x","y"]],["a",["z"]]]`), &e); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(e); string(b) != `{"b":["x","y"],"a":["z"]}` {
		t.Errorf("pairs: %s", b)
	}
	if err := json.Unmarshal([]byte(`null`), &e); err != nil || !e.Empty() {
		t.Errorf("null: %v, %v", err, e.Keys())
	}
	var in Input
	if err := json.Unmarshal([]byte(`[["f",{"file":{"client_name":"a","client_type":"b","size":1,"error":3,"type":"x/y"}}],["g",{"file":{"client_name":"a","client_type":"b","size":1,"error":0}}]]`), &in); err != nil {
		t.Fatal(err)
	}
	if f, _ := in.Get("f"); f.File.Err == nil {
		t.Error("error 3 read as no error")
	}
	if g, _ := in.Get("g"); g.File.Err != nil {
		t.Error("error 0 read as an error")
	}
}

// TransformsRequest::cleanArray counts each key with its parent's dotted
// prefix: a[b][c]=1 is "a", "a.b" and "a.b.c".
func TestKeyBytes_DottedPrefixes(t *testing.T) {
	in, _ := ParseQuery("a[b][c]=1&dd=2&e[]=x&e[]=y", DefaultLimits)
	// a 1, a.b 3, a.b.c 5, dd 2, e 1, e.0 3, e.1 3
	if got := KeyBytes(in); got != 18 {
		t.Errorf("KeyBytes = %d, want 18", got)
	}
}

// TestPathExtension: pathinfo's extension of the base name, and of a
// client's name, whose folders a backslash ends too.
func TestPathExtension(t *testing.T) {
	for in, want := range map[string]string{
		"a.m4a": "m4a", "Voice memo.M4A": "M4A", "dir.x/name": "", "a.b/c.heic": "heic", "a.m4a/": "m4a", "noext": "",
		".hidden": "hidden", "a.": "", "": "", "/": "",
	} {
		if got := PathExtension(in); got != want {
			t.Errorf("PathExtension(%q): %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"a.php": "php", `x\a.php`: "php", "a.php/": "", `a.php\b`: "", "dir.x/name": "",
	} {
		if got := ClientExtension(in); got != want {
			t.Errorf("ClientExtension(%q): %q, want %q", in, got, want)
		}
	}
}
