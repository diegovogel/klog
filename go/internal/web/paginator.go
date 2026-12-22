package web

import (
	"strconv"

	"github.com/diegovogel/klog/internal/validate"
)

// PaginationView is what vendor/pagination/tailwind prints for a
// LengthAwarePaginator: Show is hasPages(); HasSummary, First and Last are
// firstItem() and lastItem() (absent when the page has no items); OnFirst
// is onFirstPage(); Elements are the paginator's elements(); HasMore is
// hasMorePages().
type PaginationView struct {
	Show, HasSummary   bool
	First, Last, Total int
	OnFirst            bool
	PrevURL            string
	Elements           []PageElement
	HasMore            bool
	NextURL            string
}

// PageElement is one entry of elements(): the "..." string (Dots) or a
// run of page links.
type PageElement struct {
	Dots  bool
	Pages []PageLink
}

// PageLink is one numbered link; Current is the page being shown.
type PageLink struct {
	N       int
	URL     string
	Current bool
}

// onEachSide is the paginator's default $onEachSide.
const onEachSide = 3

// currentPage is Laravel's Paginator::resolveCurrentPage for "page": the
// value when filter_var($page, FILTER_VALIDATE_INT) accepts it and it is
// at least 1, else 1. filter_var casts a scalar to a string first, so a
// JSON body's float counts when its precision-14 string is an integer
// ({"page":2.0} and {"page":20e-1} are page 2, 1e14 is "1.0E+14" and so
// page 1). An array, null or false is 1.
func currentPage(in validate.Input) int {
	v, ok := in.Get("page")
	if !ok {
		return 1
	}
	n, ok := validate.FilterInt(v)
	if !ok || n < 1 {
		return 1
	}
	return int(n)
}

// feedURL is the feed paginator's url($page) as a path: PHP writes
// http://host?page=N, which the parity client reads as the same path and
// query.
func feedURL(page int) string {
	return "/?page=" + strconv.Itoa(page)
}

// paginationView is LengthAwarePaginator over a page of count items, with
// perPage items a page and total in all, linking with url.
func paginationView(page, perPage, total, count int, url func(int) string) PaginationView {
	last := max((total+perPage-1)/perPage, 1)
	v := PaginationView{Total: total, OnFirst: page <= 1, HasMore: page < last}
	v.Show = page != 1 || v.HasMore
	if count > 0 {
		v.HasSummary = true
		v.First = (page-1)*perPage + 1
		v.Last = v.First + count - 1
	}
	if !v.OnFirst {
		v.PrevURL = url(page - 1)
	}
	if v.HasMore {
		v.NextURL = url(page + 1)
	}
	v.Elements = urlWindow(page, last, url)
	return v
}

// urlWindow is Paginator::elements over Laravel 12's UrlWindow with
// onEachSide 3: every page when there are fewer than 14, else the first
// pages, a slider around the current page and the last pages, with "..."
// between runs.
func urlWindow(current, last int, url func(int) string) []PageElement {
	links := func(from, to int) PageElement {
		var e PageElement
		for n := from; n <= to; n++ {
			e.Pages = append(e.Pages, PageLink{N: n, URL: url(n), Current: n == current})
		}
		return e
	}
	dots := PageElement{Dots: true}
	if last < onEachSide*2+8 {
		return []PageElement{links(1, last)}
	}
	window := onEachSide + 4
	switch {
	case current <= window:
		return []PageElement{links(1, window+onEachSide), dots, links(last-1, last)}
	case current > last-window:
		return []PageElement{links(1, 2), dots, links(last-(window+(onEachSide-1)), last)}
	}
	return []PageElement{links(1, 2), dots, links(current-onEachSide, current+onEachSide), dots, links(last-1, last)}
}
