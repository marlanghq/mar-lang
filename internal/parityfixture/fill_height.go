package parityfixture

import "fmt"

// FillSource is the program both clients lay out for the `height fill` rule
// (docs/adrs/0044): one page per case at /c/<name>, read by
// internal/jsserve/fill_height_test.go in Chrome and by
// internal/iosbundle/ios_fill_height_test.go on a simulator.
//
// The boxes that set heights are images with a `size`, which take the same
// box on both clients whether or not the file arrives (ADR 0043); none of
// these files exists. Text is there to be the view that fills.
const FillSource = `module Main exposing (main)


import UI exposing
    ( navigationStack, navigationTitle, vstack, hstack, text, centered
    , form, section, spacer, image, size, px, height, fill
    )


box : String -> Int -> View ()
box src h =
    image [ size (px 40) (px h) ] { src = src, alt = "" }


nav : List (View ()) -> View ()
nav children =
    navigationStack [ navigationTitle "Fill" ] children


caseView : String -> View ()
caseView name =
    case name of
        "room-column" ->
            nav [ vstack [] [ box "/g1.png" 40, box "/g2.png" 40, text [] "L" ] ]

        "room-body" ->
            nav [ box "/n1.png" 40, box "/n2.png" 40 ]

        "body-fill" ->
            nav [ text [ height fill ] "P" ]

        "body-rest" ->
            nav [ box "/a.png" 100, text [ height fill ] "P", box "/b.png" 100 ]

        "body-top" ->
            nav [ vstack [] [ box "/a.png" 100 ] ]

        "column-content" ->
            nav [ vstack [] [ box "/a.png" 100, text [ height fill ] "P", box "/b.png" 100 ] ]

        "column-given" ->
            nav [ vstack [ height fill ] [ box "/a.png" 100, text [ height fill ] "P", box "/b.png" 100 ] ]

        "column-share" ->
            nav [ vstack [ height fill ] [ text [ height fill ] "P", text [ height fill ] "Q" ] ]

        "column-nested" ->
            nav [ vstack [ height fill ] [ box "/a.png" 100, vstack [ height fill ] [ text [ height fill ] "P" ] ] ]

        "column-inner-content" ->
            nav [ vstack [ height fill ] [ vstack [] [ text [ height fill ] "P" ] ] ]

        "column-spacer-content" ->
            nav [ vstack [] [ box "/a.png" 100, spacer, box "/b.png" 100 ] ]

        "column-spacer-given" ->
            nav [ vstack [ height fill ] [ box "/a.png" 100, spacer, box "/b.png" 100 ] ]

        "column-image" ->
            nav [ vstack [] [ box "/a.png" 100, image [ size (px 40) (px 30), height fill ] { src = "/p.png", alt = "" } ] ]

        "row-text" ->
            nav [ hstack [] [ text [] "A", text [ height fill ] "P" ] ]

        "row-tall" ->
            nav [ hstack [] [ box "/a.png" 100, text [ height fill ] "P" ] ]

        "row-given" ->
            nav [ hstack [ height fill ] [ text [] "A", text [ height fill ] "P" ] ]

        "row-column" ->
            nav [ hstack [] [ box "/a.png" 100, vstack [ height fill ] [ box "/c.png" 20, text [ height fill ] "P" ] ] ]

        "row-in-content" ->
            nav [ vstack [] [ hstack [ height fill ] [ box "/a.png" 100, text [ height fill ] "P" ] ] ]

        "centered-fill" ->
            nav [ centered (text [ height fill ] "P") ]

        "centered-content" ->
            nav [ vstack [] [ box "/a.png" 100, centered (text [] "P") ] ]

        "centered-share" ->
            nav [ vstack [ height fill ] [ box "/a.png" 100, centered (text [] "P") ] ]

        "centered-column" ->
            nav [ centered (vstack [ height fill ] [ box "/a.png" 100, text [ height fill ] "P" ]) ]

        "centered-column-content" ->
            nav [ centered (vstack [] [ box "/a.png" 100, text [ height fill ] "P" ]) ]

        "section" ->
            nav [ form [ section [] [ text [ height fill ] "P" ], section [] [ text [] "Q" ] ] ]

        "root-fill" ->
            vstack [ height fill ] [ box "/a.png" 100, text [ height fill ] "P" ]

        "root-content" ->
            vstack [] [ box "/a.png" 100, text [ height fill ] "P" ]

        _ ->
            text [] ("no case " ++ name)


casePath : Path { name : String }
casePath = "/c/{name:String}"


cases : Page
cases =
    Page.dynamic
        { path = casePath
        , title = "Fill"
        , init = \_ -> ((), Cmd.none)
        , update = \_ _ m -> (m, Cmd.none)
        , view = \params _ -> caseView params.name
        , subscriptions = \_ _ -> Sub.none
        }


home : Page
home =
    Page.create
        { path = "/"
        , title = "Fill"
        , init = ((), Cmd.none)
        , update = \_ m -> (m, Cmd.none)
        , view = \_ -> caseView "body-fill"
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ home, cases ]
`

// FillRoom is what a client's chrome and spacing come to, measured on the
// reference pages of FillSource: the rule is the same on both clients, but
// the room it shares out is not. The bar above the page body is the
// platform's (the web's is taller), and so are the gaps between the
// children of a stack.
type FillRoom struct {
	// Body is the height of the page body under a navigation bar: the
	// box of .mar-nav-body on the web, the navigationStack's on the phone
	// (room-column).
	Body float64
	// BodyGap is the space between two children of the page body
	// (room-body), Gap between two children of a vstack (room-column).
	BodyGap, Gap float64
	// Line is the height of one line of text (room-column).
	Line float64
	// Page holds the heights of every view of the page being checked, by
	// FillCase.Probe naming.
	Page map[string]float64
}

// H is the height of another view of the same page.
func (r FillRoom) H(probe string) float64 { return r.Page[probe] }

// FillCase is one view of one page of FillSource and the height the rule
// gives it.
//
// A view is named the way both probes name it: a text by its words, an
// image by its src, and any other view by its tag and the first text or
// image inside it ("centered:P"), or by its tag alone when there is none
// ("spacer"). "body" is the box the page lays its view out in: the body
// under the navigation bar, or the page itself when it has none.
type FillCase struct {
	Page, Probe string
	// Top measures how far below the top of the page body the view starts,
	// instead of its height.
	Top bool
	// Want is the rule, in the room the client has.
	Want func(FillRoom) float64
	// Chrome is what Chrome measured for it on a 393x852 viewport, where
	// Body is 659.6, BodyGap 24, Gap 6 and Line 25, and a page with no
	// navigation bar is 804 tall.
	Chrome float64
}

// FillCases are the views the rule is checked on, container by container.
var FillCases = []FillCase{
	// The page body is a column as tall as the screen below the bar: a
	// filling child takes all of it, or what the others leave, and what
	// does not fill sits at its top.
	{Page: "body-fill", Probe: "P", Want: func(r FillRoom) float64 { return r.Body }, Chrome: 659.6},
	{Page: "body-rest", Probe: "P", Want: func(r FillRoom) float64 { return r.Body - 200 - 2*r.BodyGap }, Chrome: 411.6},
	{Page: "body-top", Probe: "/a.png", Top: true, Want: func(FillRoom) float64 { return 0 }, Chrome: 0},

	// A column whose height comes from its content has nothing left over:
	// a filling child keeps its own height, a spacer takes none.
	{Page: "column-content", Probe: "P", Want: func(r FillRoom) float64 { return r.Line }, Chrome: 25},
	{Page: "column-spacer-content", Probe: "spacer", Want: func(FillRoom) float64 { return 0 }, Chrome: 0},
	{Page: "column-image", Probe: "/p.png", Want: func(FillRoom) float64 { return 30 }, Chrome: 30},
	// A column with a height of its own shares what its other children
	// leave among the ones that fill, equally.
	{Page: "column-given", Probe: "P", Want: func(r FillRoom) float64 { return r.Body - 200 - 2*r.Gap }, Chrome: 447.6},
	{Page: "column-share", Probe: "P", Want: func(r FillRoom) float64 { return (r.Body - r.Gap) / 2 }, Chrome: 326.8},
	{Page: "column-share", Probe: "Q", Want: func(r FillRoom) float64 { return (r.Body - r.Gap) / 2 }, Chrome: 326.8},
	{Page: "column-spacer-given", Probe: "spacer", Want: func(r FillRoom) float64 { return r.Body - 200 - 2*r.Gap }, Chrome: 447.6},
	{Page: "column-nested", Probe: "P", Want: func(r FillRoom) float64 { return r.Body - 100 - r.Gap }, Chrome: 553.6},
	{Page: "column-inner-content", Probe: "P", Want: func(r FillRoom) float64 { return r.Line }, Chrome: 25},

	// A row gives a filling child its height: its own when it fills a
	// container with one, its tallest child's otherwise.
	{Page: "row-text", Probe: "P", Want: func(r FillRoom) float64 { return r.Line }, Chrome: 25},
	{Page: "row-tall", Probe: "P", Want: func(FillRoom) float64 { return 100 }, Chrome: 100},
	{Page: "row-given", Probe: "P", Want: func(r FillRoom) float64 { return r.Body }, Chrome: 659.6},
	{Page: "row-column", Probe: "P", Want: func(r FillRoom) float64 { return 100 - 20 - r.Gap }, Chrome: 74},
	{Page: "row-in-content", Probe: "P", Want: func(FillRoom) float64 { return 100 }, Chrome: 100},

	// `centered` fills like a view with `height fill`, and gives its one
	// child all of its height.
	{Page: "centered-fill", Probe: "P", Want: func(r FillRoom) float64 { return r.Body }, Chrome: 659.6},
	{Page: "centered-content", Probe: "centered:P", Want: func(r FillRoom) float64 { return r.Line }, Chrome: 25},
	{Page: "centered-share", Probe: "centered:P", Want: func(r FillRoom) float64 { return r.Body - 100 - r.Gap }, Chrome: 553.6},
	{Page: "centered-column", Probe: "P", Want: func(r FillRoom) float64 { return r.Body - 100 - r.Gap }, Chrome: 553.6},
	{Page: "centered-column-content", Probe: "P", Want: func(r FillRoom) float64 { return r.Line }, Chrome: 25},

	// A section's row is as tall as what it shows: as tall as the same
	// row without `height fill`.
	{Page: "section", Probe: "P", Want: func(r FillRoom) float64 { return r.H("Q") }, Chrome: 43.5},

	// A page with no navigation bar is a column at least as tall as the
	// screen, like the page body.
	{Page: "root-fill", Probe: "P", Want: func(r FillRoom) float64 { return r.H("body") - 100 - r.Gap }, Chrome: 698},
	{Page: "root-content", Probe: "P", Want: func(r FillRoom) float64 { return r.Line }, Chrome: 25},
}

// FillRoomPages are the reference pages FillRoom is measured on.
var FillRoomPages = []string{"room-column", "room-body"}

// MeasureFillRoom works the room out from the boxes a client gave the
// reference pages: boxes[page][probe] = {top, height}.
func MeasureFillRoom(boxes map[string]map[string][2]float64) FillRoom {
	col, body := boxes["room-column"], boxes["room-body"]
	gap := func(page map[string][2]float64, a, b string) float64 {
		return page[b][0] - (page[a][0] + page[a][1])
	}
	return FillRoom{
		Body:    col["body"][1],
		BodyGap: gap(body, "/n1.png", "/n2.png"),
		Gap:     gap(col, "/g1.png", "/g2.png"),
		Line:    col["L"][1],
	}
}

// FillPages is every page FillSource has, references first.
func FillPages() []string {
	pages := append([]string{}, FillRoomPages...)
	seen := map[string]bool{}
	for _, c := range FillCases {
		if !seen[c.Page] {
			seen[c.Page] = true
			pages = append(pages, c.Page)
		}
	}
	return pages
}

// FillMismatches holds a client's boxes (boxes[page][probe] = {top,
// height}) to the rule, in the room the client measured, and returns one
// line for each view more than half a point away from it. A view the client
// did not report is a mismatch too: a probe that lost its view would
// otherwise pass every case.
func FillMismatches(boxes map[string]map[string][2]float64) []string {
	room := MeasureFillRoom(boxes)
	var out []string
	for _, c := range FillCases {
		page := boxes[c.Page]
		box, ok := page[c.Probe]
		if !ok {
			out = append(out, c.Page+" "+c.Probe+": not on the page")
			continue
		}
		room.Page = map[string]float64{}
		for name, b := range page {
			room.Page[name] = b[1]
		}
		got := box[1]
		if c.Top {
			body, ok := page["body"]
			if !ok {
				out = append(out, c.Page+": no page body to measure from")
				continue
			}
			got = box[0] - body[0]
		}
		want := c.Want(room)
		if got-want > 0.5 || want-got > 0.5 {
			what := "height"
			if c.Top {
				what = "top"
			}
			out = append(out, fmt.Sprintf("%s %s: %s %.1f, the rule gives %.1f", c.Page, c.Probe, what, got, want))
		}
	}
	return out
}
