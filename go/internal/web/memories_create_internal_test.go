package web

import (
	"testing"

	"github.com/diegovogel/klog/internal/validate"
)

// PHP 8's $id == $value for the create form's old children and tags.
func TestLooseEqualsID(t *testing.T) {
	for _, c := range []struct {
		v    validate.Value
		want bool
	}{
		{validate.StringValue("1"), true},
		{validate.StringValue(" 1"), true},
		{validate.StringValue("1 \n"), true},
		{validate.StringValue("+1"), true},
		{validate.StringValue("1.0"), true},
		{validate.StringValue("1e0"), true},
		{validate.StringValue("01"), true},
		{validate.StringValue("1abc"), false},
		{validate.StringValue("0x1"), false},
		{validate.StringValue(""), false},
		{validate.StringValue("2"), false},
		{validate.StringValue("99999999999999999999"), false},
		{validate.Value{Kind: validate.KindNumber, Str: "1"}, true},
		{validate.Value{Kind: validate.KindNumber, Str: "1.0"}, false},
		{validate.Value{Kind: validate.KindBool, Bool: true}, false},
	} {
		if got := looseEqualsID(1, c.v); got != c.want {
			t.Errorf("1 == %+v: %v, want %v", c.v, got, c.want)
		}
	}
}

// ErrorsView.First of a wildcard key is the first message of the first
// key it matches, in the order the bag holds them.
func TestErrorsViewWildcard(t *testing.T) {
	var bag validate.Errors
	bag.Add("media", "too many")
	bag.Add("media.3", "third")
	bag.Add("media.1", "first one")
	e := ErrorsView{e: bag}
	if got := e.First("media.*"); got != "third" {
		t.Errorf("First(media.*) = %q, want third", got)
	}
	if !e.Has("media.*") || e.Has("clippings.*") {
		t.Error("Has is wrong")
	}
	if got := e.First("media"); got != "too many" {
		t.Errorf("First(media) = %q", got)
	}
}
