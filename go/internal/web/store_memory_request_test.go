package web_test

import (
	"net/url"
	"slices"
	"testing"
)

// Ports of StoreMemoryRequestTest. PHP posts today's date; so does this,
// at storeApp's clock.

const storeToday = "2026-03-20"

func postClipping(t *testing.T, clipping string) []string {
	t.Helper()
	_, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"memory_date": {storeToday}, "clippings[]": {clipping}}).Status(302)
	return cl.Session().Errors("default").Get("clippings.0")
}

func TestStoreMemoryRequest_StoreMemoryRequestValidation_AcceptsHttpsClippingURLs(t *testing.T) {
	if got := postClipping(t, "https://example.com/article"); len(got) != 0 {
		t.Errorf("clippings.0 errors %q", got)
	}
}

func TestStoreMemoryRequest_StoreMemoryRequestValidation_AcceptsHttpClippingURLs(t *testing.T) {
	if got := postClipping(t, "http://example.com/article"); len(got) != 0 {
		t.Errorf("clippings.0 errors %q", got)
	}
}

func TestStoreMemoryRequest_StoreMemoryRequestValidation_RejectsJavascriptClippingURLs(t *testing.T) {
	if got := postClipping(t, "javascript:alert(1)"); len(got) == 0 {
		t.Error("javascript: accepted")
	}
}

func TestStoreMemoryRequest_StoreMemoryRequestValidation_RejectsDataClippingURLs(t *testing.T) {
	if got := postClipping(t, "data:text/html,<script>alert(1)</script>"); len(got) == 0 {
		t.Error("data: accepted")
	}
}

func TestStoreMemoryRequest_StoreMemoryRequestValidation_RejectsScalarClippingsAndUploadsWithAValidationMessage(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"memory_date": {storeToday}, "clippings": {"x"}, "uploads": {"x"}, "new_children": {"x"}, "new_tags": {"x"}}).
		Status(302)
	errs := cl.Session().Errors("default")
	for key, want := range map[string]string{
		"clippings":    "The clippings field must be an array.",
		"uploads":      "The uploads field must be an array.",
		"new_children": "The new children field must be an array.",
		"new_tags":     "The new tags field must be an array.",
	} {
		if got := errs.Get(key); !slices.Contains(got, want) {
			t.Errorf("%s errors %q, want %q", key, got, want)
		}
	}
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

// D44: a list field sent empty is null, which means none.
func TestStoreMemoryRequest_StoreMemoryRequestValidation_StoresTheMemoryWhenListFieldsAreSentEmpty(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"memory_date": {storeToday}, "clippings": {""}, "uploads": {""}, "new_children": {""},
		"new_tags": {""}, "children": {""}, "tags": {""}}).SessionHasNoErrors("default").RedirectsTo("/")
	if n := memoryCount(t, a); n != 1 {
		t.Errorf("%d memories", n)
	}
	for _, table := range []string{"media", "web_clippings", "child_memory", "memory_tag", "children", "tags"} {
		if n := countRows(t, a, "SELECT count(*) FROM "+table); n != 0 {
			t.Errorf("%d %s rows", n, table)
		}
	}
}
