package parityfixture

// ImageBox is one UI.image laid out by both clients: the box the web's
// .mar-image CSS and applyImageAttrs draw, and the box the phone's
// MarImageBox gives the picture (MarBuiltins.imageBox, which
// internal/iosbundle/image_box_test.go runs against these cases).
type ImageBox struct {
	Name string
	// Size is the `size` attr, w by h. {0, 0} is no `size`, and so is a
	// side of 0 or less.
	Size [2]float64
	// Natural is the picture's own size in pixels. {0, 0} is a picture
	// that has not arrived yet.
	Natural [2]float64
	// Fill is `width fill`, FillHeight is `height fill`.
	Fill, FillHeight bool
	// Available is the width the image is offered: a section row's or a
	// column's content width. -1 is a container that does not say.
	Available float64
	// AvailableHeight is the height a `height fill` image is given: what is
	// left of a navigation body or of a column that fills its height. It
	// plays no part in a case without `height fill`.
	AvailableHeight float64
	// Want is the box, rounded to whole pixels. The cases with a Chrome
	// note were measured there (a section row at 1024 and 375 wide, a
	// vstack at 1024, a navigation body on a 393x852 phone); the rest
	// follow from the same CSS.
	Want [2]float64
}

// ImageBoxes are the boxes an image takes. The ones with `size` are known
// before the picture arrives, which is what keeps the page from moving when
// it does: Natural plays no part in them.
var ImageBoxes = []ImageBox{
	// Chrome, section row 926 wide: the picture's own width is capped.
	{Name: "no size, wide picture, capped", Natural: [2]float64{1600, 900}, Available: 926, Want: [2]float64{926, 521}},
	// Chrome, vstack 960 wide: a small picture keeps its own size.
	{Name: "no size, small picture, never enlarged", Natural: [2]float64{64, 64}, Available: 960, Want: [2]float64{64, 64}},
	// Chrome, centered vstack 960 wide.
	{Name: "no size, square picture", Natural: [2]float64{512, 512}, Available: 960, Want: [2]float64{512, 512}},
	// Chrome, vstack 960 wide: width fill enlarges.
	{Name: "no size, width fill", Natural: [2]float64{64, 64}, Fill: true, Available: 960, Want: [2]float64{960, 960}},
	{Name: "no size, not arrived", Available: 960, Want: [2]float64{0, 0}},
	// Chrome, vstack 329 wide on a phone: the width is there before the
	// picture, the height is not.
	{Name: "no size, not arrived, width fill", Fill: true, Available: 329, Want: [2]float64{329, 0}},
	{Name: "no size, container does not say", Natural: [2]float64{1600, 900}, Available: -1, Want: [2]float64{1600, 900}},

	// Chrome, section row 926 wide: the frame shrinks and keeps 16:9.
	{Name: "size wider than the row", Size: [2]float64{1600, 900}, Available: 926, Want: [2]float64{926, 521}},
	// Chrome, section row 277 wide (a 375 phone).
	{Name: "size wider than a phone row", Size: [2]float64{1600, 900}, Available: 277, Want: [2]float64{277, 156}},
	// Chrome, section row 926 wide.
	{Name: "size 64x64", Size: [2]float64{64, 64}, Natural: [2]float64{1600, 900}, Available: 926, Want: [2]float64{64, 64}},
	// Chrome: a file that fails to load keeps this box too (a frame stays
	// 64x64; an image without `size` stays 0x0).
	{Name: "size 64x64, not arrived", Size: [2]float64{64, 64}, Available: 926, Want: [2]float64{64, 64}},
	// Chrome, section row 926 wide, then 277 wide.
	{Name: "size 300x300", Size: [2]float64{300, 300}, Natural: [2]float64{1600, 900}, Available: 926, Want: [2]float64{300, 300}},
	{Name: "size 300x300 on a phone", Size: [2]float64{300, 300}, Available: 277, Want: [2]float64{277, 277}},
	// Chrome, vstack 960 wide: width fill spans the width at the frame's shape.
	{Name: "size 16x9, width fill", Size: [2]float64{16, 9}, Natural: [2]float64{600, 900}, Fill: true, Available: 960, Want: [2]float64{960, 540}},
	{Name: "size 16x9, width fill, not arrived", Size: [2]float64{16, 9}, Fill: true, Available: 960, Want: [2]float64{960, 540}},
	// A column narrower than the frame.
	{Name: "size 120x80 in a column 107 wide", Size: [2]float64{120, 80}, Available: 107, Want: [2]float64{107, 71}},
	{Name: "size, container does not say", Size: [2]float64{120, 80}, Available: -1, Want: [2]float64{120, 80}},
	{Name: "size with a side of 0 is no size", Size: [2]float64{0, 50}, Natural: [2]float64{64, 64}, Available: 960, Want: [2]float64{64, 64}},
	{Name: "size with a negative side is no size", Size: [2]float64{-5, 50}, Natural: [2]float64{64, 64}, Available: 960, Want: [2]float64{64, 64}},

	// Chrome, a navigation body 329x660 on a 393x852 phone: both fills take
	// the whole body, with a frame or without, and cover crops the picture.
	{Name: "size 16:9, both fills", Size: [2]float64{1600, 900}, Natural: [2]float64{1600, 900}, Fill: true, FillHeight: true, Available: 329, AvailableHeight: 660, Want: [2]float64{329, 660}},
	{Name: "no size, both fills", Natural: [2]float64{1600, 900}, Fill: true, FillHeight: true, Available: 329, AvailableHeight: 660, Want: [2]float64{329, 660}},
	{Name: "no size, both fills, not arrived", Fill: true, FillHeight: true, Available: 329, AvailableHeight: 598, Want: [2]float64{329, 598}},
	// Chrome, a vstack filling that body, 598 left between two lines of
	// text: height fill takes it, and the frame keeps its width.
	{Name: "size 64x64, height fill", Size: [2]float64{64, 64}, Natural: [2]float64{512, 512}, FillHeight: true, Available: 329, AvailableHeight: 598, Want: [2]float64{64, 598}},
	// Chrome, the same (the last with the column cut to leave 100): without
	// a frame the width follows the height at the picture's shape, capped by
	// the row.
	{Name: "no size, small picture, height fill", Natural: [2]float64{64, 64}, FillHeight: true, Available: 329, AvailableHeight: 598, Want: [2]float64{329, 598}},
	{Name: "no size, wide picture, height fill", Natural: [2]float64{1600, 900}, FillHeight: true, Available: 329, AvailableHeight: 598, Want: [2]float64{329, 598}},
	{Name: "no size, height fill, room to spare", Natural: [2]float64{64, 32}, FillHeight: true, Available: 329, AvailableHeight: 100, Want: [2]float64{200, 100}},
	// Chrome, the same before the picture arrives: the height is there,
	// the width is not.
	{Name: "no size, height fill, not arrived", FillHeight: true, Available: 329, AvailableHeight: 598, Want: [2]float64{0, 598}},
}
