package validate

import (
	"encoding/json"
	"testing"
)

// TestFilterBool_SameAsPHP: FilterBool against filter_var(...,
// FILTER_VALIDATE_BOOLEAN) and $request->boolean() under PHP
// (filter_bool.json).
func TestFilterBool_SameAsPHP(t *testing.T) {
	var g struct {
		Values []struct {
			In  json.RawMessage `json:"in"`
			Out bool            `json:"out"`
		} `json:"values"`
		JSON []struct {
			In  string `json:"in"`
			Out bool   `json:"out"`
		} `json:"json"`
		Requests []struct {
			JSON bool            `json:"json"`
			In   json.RawMessage `json:"in"`
			Out  bool            `json:"out"`
		} `json:"requests"`
	}
	loadGolden(t, "filter_bool.json", &g)
	if len(g.Values) < 500 || len(g.JSON) == 0 || len(g.Requests) == 0 {
		t.Fatalf("golden too small: %d, %d, %d", len(g.Values), len(g.JSON), len(g.Requests))
	}
	for _, c := range g.Values {
		in := pairsFromGolden(t, c.In)
		v, _ := in.Get("v")
		if got := FilterBool(v); got != c.Out {
			t.Errorf("FilterBool(%s) = %v, PHP %v", c.In, got, c.Out)
		}
	}
	for _, c := range g.JSON {
		// Through the JSON body parser, so a number keeps its literal text.
		in := ParseJSON([]byte(`{"v":` + c.In + `}`))
		v, ok := in.Get("v")
		if !ok {
			t.Fatalf("ParseJSON lost %s", c.In)
		}
		if got := FilterBool(v); got != c.Out {
			t.Errorf("FilterBool(json %s) = %v, PHP %v", c.In, got, c.Out)
		}
	}
	for _, c := range g.Requests {
		in := Clean(pairsFromGolden(t, c.In))
		v, _ := in.Get("remember") // absent: Value{}, PHP's default false
		if got := FilterBool(v); got != c.Out {
			t.Errorf("boolean('remember') for %s (json %v) = %v, PHP %v", c.In, c.JSON, got, c.Out)
		}
	}
}

// TestFilterBool_NotTruthiness: values PHP's truthiness and FilterBool
// disagree on, and a file, which $request->input() never returns.
func TestFilterBool_NotTruthiness(t *testing.T) {
	var arr Input
	arr.Set("0", StringValue("1"))
	for _, c := range []struct {
		name string
		v    Value
		want bool
	}{
		{"false", StringValue("false"), false},
		{"2", StringValue("2"), false},
		{"off", StringValue("off"), false},
		{"array", MapValue(arr), false},
		{"file", Value{Kind: KindFile, File: &UploadedFile{}}, false},
		{"null", Value{}, false},
		{"a non-ASCII lookalike", StringValue("yeſ"), false}, // Unicode case folding maps it to "yes"
		{"KindNumber 1.0", Value{Kind: KindNumber, Str: "1.0"}, true},
		{"bool true", Value{Kind: KindBool, Bool: true}, true},
	} {
		if got := FilterBool(c.v); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
