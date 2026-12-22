package seed

import (
	"math/rand/v2"
	"strings"
)

// words are Faker's kind of filler text.
var words = strings.Fields(`
ab accusamus ad adipisci alias aliquam amet animi aperiam architecto asperiores assumenda at atque aut autem
beatae blanditiis commodi consectetur consequatur corporis corrupti culpa cum cumque cupiditate debitis delectus
deleniti deserunt dicta dignissimos distinctio dolor dolorem doloribus ducimus ea eaque earum eius eligendi enim
eos error esse est et eum eveniet ex excepturi exercitationem expedita explicabo facere facilis fuga fugiat fugit
harum hic id illo illum impedit in incidunt inventore ipsa ipsum iste itaque iure iusto labore laboriosam`)

// between is rand($lo, $hi), both ends included.
func between(r *rand.Rand, lo, hi int) int { return lo + r.IntN(hi-lo+1) }

func pick[T any](r *rand.Rand, from []T) T { return from[r.IntN(len(from))] }

func someWords(r *rand.Rand, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = pick(r, words)
	}
	return out
}

func capitalize(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// title is Str::title over one to five words.
func title(r *rand.Rand) string {
	w := someWords(r, between(r, 1, 5))
	for i := range w {
		w[i] = capitalize(w[i])
	}
	return strings.Join(w, " ")
}

// paragraph is Faker's paragraph($n): none for 0, else about n sentences of
// about six words.
func paragraph(r *rand.Rand, n int) string {
	if n == 0 {
		return ""
	}
	around := func(n int) int { return n*between(r, 60, 140)/100 + 1 }
	sentences := make([]string, around(n))
	for i := range sentences {
		w := someWords(r, around(6))
		w[0] = capitalize(w[0])
		sentences[i] = strings.Join(w, " ") + "."
	}
	return strings.Join(sentences, " ")
}
