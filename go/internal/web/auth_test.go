package web_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
)

// D45: an array old email fails the string rule and renders an empty field
// (PHP's login.blade.php checks is_string before printing it).
func TestAuth_Login_ShouldRenderAnEmptyEmailFieldWhenTheOldEmailIsAnArray(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.Post("/login", url.Values{"email[]": {"a"}, "password": {"secret"}}, "Referer", "http://localhost/login").RedirectsTo("/login")
	page := cl.Get("/login").Status(200).Contains("The email field must be a string.")
	if !strings.Contains(page.Text(), `value=""`) {
		t.Errorf("the email field is not empty:\n%s", page.Text())
	}
}
