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

// Str::is, as MessageBag::first matches a wildcard key.
func TestStrIs(t *testing.T) {
	for _, c := range []struct {
		pattern, value string
		want           bool
	}{
		{"media.*", "media.0", true},
		{"media.*", "media.0.1", true},
		{"media.*", "media", false},
		{"media.*", "medias.0", false},
		{"*", "anything", true},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXbY", false},
		{"title", "title", true},
		{"title", "titles", false},
		{"tags.*", "tags.\xff", false},
		{"*", "tags.\xff", true},
		{"tags.\xff", "tags.\xff", true},
		{"tags.*", "tags.\u00e9", true},
	} {
		if got := strIs(c.pattern, c.value); got != c.want {
			t.Errorf("Str::is(%q, %q) = %v, want %v", c.pattern, c.value, got, c.want)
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
