package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mar/internal/project"
)

// `mar check` points out an image whose picture is a file in public/ and that
// has no `size`, with the line that keeps its place (ADR 0043), read from the
// file as a browser shows it and spelled with the names that reach UI at that
// point, as the compiler binds them. It names only what it is sure of, and it
// is a warning: the exit code stays 0.
func TestCheckPointsOutUnsizedPublicImages(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, body []byte) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("mar.json", []byte(`{"name":"pictures","locale":"en"}`))
	write("public/img/wide.png", encodePNG(t, 160, 90))
	write("public/photo.jpg", withOrientation(t, encodeJPEG(t, 40, 30), 6, binary.BigEndian))
	write("public/flat.jpg", withOrientation(t, encodeJPEG(t, 40, 30), 1, binary.LittleEndian))
	write("public/anim.gif", encodeGIF(t, 8, 4))
	write("public/pic.webp", webpLossless(300, 200))
	write("public/turned.png", withPNGExif(t, encodePNG(t, 200, 100), 6, true))
	write("public/late.png", withPNGExif(t, encodePNG(t, 200, 100), 6, false))
	write("public/turned.webp", webpExtended(300, 200, 6))
	write("public/upright.webp", webpExtended(300, 200, 1))
	write("public/.hidden.png", encodePNG(t, 160, 90))
	write("public/api/logo.png", encodePNG(t, 160, 90))
	write("Main.mar", []byte(`module Main exposing (main)

import UI exposing (..)
import Frontend.Other
import Frontend.Dicty
import Frontend.UsesPics


view : () -> View ()
view _ =
    vstack []
        [ image [] { src = "/img/wide.png", alt = "wide" }
        , image [ width fill, cover ] { src = "/photo.jpg?v=2", alt = "upright photo" }
        , image [ fit ] { src = "/flat.jpg", alt = "photo" }
        , image [] { src = "/anim.gif", alt = "anim" }
        , image [] { src = "/pic.webp", alt = "webp" }
        , image [ size (px 160) (px 90) ] { src = "/img/wide.png", alt = "has a size" }
        , image [] { src = "https://example.com/wide.png", alt = "remote" }
        , image [] { src = "/missing.png", alt = "not in public" }
        , image [] { src = "/../mar.json", alt = "outside public" }
        , image Frontend.Other.attrs { src = "/img/wide.png", alt = "attrs from elsewhere" }
        , image [ Frontend.Other.sized ] { src = "/img/wide.png", alt = "an attr from elsewhere" }
        , image [ height fill ] { src = "/img/wide.png", alt = "height fill" }
        , image [ width fill, height fill, cover ] { src = "/img/wide.png", alt = "both fills" }
        , image [] { src = "/turned.png", alt = "a png turned by its eXIf" }
        , image [] { src = "/late.png", alt = "a png whose eXIf comes too late" }
        , image [] { src = "/turned.webp", alt = "a webp turned by its EXIF" }
        , image [] { src = "/upright.webp", alt = "a webp with EXIF, upright" }
        , image [] { src = "/.hidden.png", alt = "a dotfile, never served" }
        , image [] { src = "/api/logo.png", alt = "under a route the runtime owns" }
        , Frontend.Other.view
        , Frontend.Dicty.view
        , Frontend.UsesPics.view
        , local 1
        , shadowed (\_ _ -> text [] "mine")
        , letSize
        ]


local : Int -> View ()
local px =
    image [] { src = "/img/wide.png", alt = "px is a parameter here" }


shadowed : (List (Attr Image) -> { src : String, alt : String } -> View ()) -> View ()
shadowed image =
    image [] { src = "/img/wide.png", alt = "image is a parameter here" }


letSize : View ()
letSize =
    let
        size =
            3
    in
    image [] { src = "/img/wide.png", alt = "size is a let here" }


page : Page
page =
    Page.create
        { path = "/"
        , title = "Pictures"
        , init = ( (), Cmd.none )
        , update = \_ m -> ( m, Cmd.none )
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`))
	write("Frontend/Other.mar", []byte(`module Frontend.Other exposing (attrs, sized, view)


attrs : List (Attr Image)
attrs =
    [ UI.fit ]


sized : Attr Image
sized =
    UI.size (UI.px 160) (UI.px 90)


view : View msg
view =
    UI.image [ UI.fit ] { src = "/img/wide.png", alt = "qualified" }
`))
	// A later import takes a name over: here `size` is Dict's.
	write("Frontend/Dicty.mar", []byte(`module Frontend.Dicty exposing (view)

import UI exposing (..)
import Dict exposing (size)


view : View msg
view =
    image [] { src = "/img/wide.png", alt = "size is Dict's" }
`))
	// And here `image` is the app's own, which is none of the check's business.
	write("Frontend/Pics.mar", []byte(`module Frontend.Pics exposing (image)


image : List (Attr Image) -> { src : String, alt : String } -> View msg
image attrs picture =
    UI.image attrs picture
`))
	write("Frontend/UsesPics.mar", []byte(`module Frontend.UsesPics exposing (view)

import UI exposing (..)
import Frontend.Pics exposing (image)


view : View msg
view =
    image [] { src = "/img/wide.png", alt = "image is the app's" }
`))

	proj, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := imageSizeHints(proj)
	// The file is named the way `mar check` was pointed at the project, so
	// it opens from where the command ran.
	in := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	at := func(name, alt string) (string, int) { return in(name), lineOf(t, in(name), alt) }
	hint := func(name, alt, src, suggest string) imageHint {
		file, line := at(name, alt)
		return imageHint{File: file, Line: line, Src: src, Suggest: suggest}
	}
	want := []imageHint{
		hint("Frontend/Dicty.mar", "size is Dict's", "/img/wide.png", "UI.size (px 160) (px 90)"),
		hint("Frontend/Other.mar", "qualified", "/img/wide.png", "UI.size (UI.px 160) (UI.px 90)"),
		hint("Main.mar", `"wide"`, "/img/wide.png", "size (px 160) (px 90)"),
		hint("Main.mar", "upright photo", "/photo.jpg?v=2", "size (px 30) (px 40)"),
		hint("Main.mar", `alt = "photo"`, "/flat.jpg", "size (px 40) (px 30)"),
		hint("Main.mar", `"anim"`, "/anim.gif", "size (px 8) (px 4)"),
		hint("Main.mar", `"webp"`, "/pic.webp", "size (px 300) (px 200)"),
		hint("Main.mar", "a png turned by its eXIf", "/turned.png", "size (px 100) (px 200)"),
		hint("Main.mar", "eXIf comes too late", "/late.png", "size (px 200) (px 100)"),
		hint("Main.mar", "a webp with EXIF, upright", "/upright.webp", "size (px 300) (px 200)"),
		hint("Main.mar", "px is a parameter here", "/img/wide.png", "size (UI.px 160) (UI.px 90)"),
		hint("Main.mar", "size is a let here", "/img/wide.png", "UI.size (px 160) (px 90)"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("hints:\n got  %+v\n want %+v", got, want)
	}

	// What `mar check` prints: each hint where it is and with its line, and
	// nothing for the images it leaves alone. A warning, so the exit stays 0.
	var code int
	out := captureStderr(t, func() { code = runCheck(dir) })
	if code != 0 {
		t.Errorf("exit %d: an image without a size is a warning, not an error", code)
	}
	for _, h := range want {
		for _, part := range []string{fmt.Sprintf("%s:%d: the image %s has no size", h.File, h.Line, h.Src), h.Suggest} {
			if !strings.Contains(out, part) {
				t.Errorf("mar check does not print %q:\n%s", part, out)
			}
		}
	}
	if n := strings.Count(out, "Warn: "); n != len(want) {
		t.Errorf("mar check prints %d warnings, want %d:\n%s", n, len(want), out)
	}
	for _, src := range []string{"https://example.com/wide.png", "/missing.png", "/turned.webp", "/.hidden.png", "/api/logo.png"} {
		if strings.Contains(out, "the image "+src+" ") {
			t.Errorf("mar check warns about %s, which it cannot be sure of:\n%s", src, out)
		}
	}
}

// A project file that takes a library module's name is never what an
// `import UI` reaches when the app runs: the library is. So the check reads
// UI's names from the library, and a bare `image` of the library still gets
// its hint.
func TestCheckReadsUIAsTheLibrary(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string][]byte{
		"mar.json":        []byte(`{"name":"pictures","locale":"en"}`),
		"public/wide.png": encodePNG(t, 160, 90),
		"UI.mar": []byte(`module UI exposing (banner)


banner : Int
banner =
    1
`),
		"Main.mar": []byte(`module Main exposing (main)

import UI exposing (..)


view : () -> View ()
view _ =
    image [] { src = "/wide.png", alt = "the library's image" }


page : Page
page =
    Page.create
        { path = "/"
        , title = "Pictures"
        , init = ( (), Cmd.none )
        , update = \_ m -> ( m, Cmd.none )
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`),
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	proj, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(dir, "Main.mar")
	want := []imageHint{{File: main, Line: lineOf(t, main, "the library's image"), Src: "/wide.png", Suggest: "size (px 160) (px 90)"}}
	if got := imageSizeHints(proj); !reflect.DeepEqual(got, want) {
		t.Errorf("hints:\n got  %+v\n want %+v", got, want)
	}
}

// lineOf is the line of file holding needle, which must be there once.
func lineOf(t *testing.T, file, needle string) int {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(src), needle) != 1 {
		t.Fatalf("%s holds %q %d times, want once", file, needle, strings.Count(string(src), needle))
	}
	return strings.Count(string(src[:strings.Index(string(src), needle)]), "\n") + 1
}

// The three WebP headers: the canvas of an extended file, a lossy frame and a
// lossless one.
func TestWebPSizeReadsEachHeader(t *testing.T) {
	riff := func(chunk string, body []byte) []byte {
		b := []byte("RIFF\x00\x00\x00\x00WEBP" + chunk + "\x00\x00\x00\x00")
		b = append(b, body...)
		for len(b) < 40 {
			b = append(b, 0)
		}
		return b
	}
	vp8x := make([]byte, 10)
	vp8x[4], vp8x[5], vp8x[6] = 0x7f, 0x07, 0 // 1920 - 1
	vp8x[7], vp8x[8], vp8x[9] = 0x37, 0x04, 0 // 1080 - 1
	vp8 := []byte{0, 0, 0, 0x9d, 0x01, 0x2a, 0, 0, 0, 0}
	binary.LittleEndian.PutUint16(vp8[6:], 640)
	binary.LittleEndian.PutUint16(vp8[8:], 480)
	for _, c := range []struct {
		name string
		file []byte
		w, h int
	}{
		{"VP8X", riff("VP8X", vp8x), 1920, 1080},
		{"VP8", riff("VP8 ", vp8), 640, 480},
		{"VP8L", webpLossless(300, 200), 300, 200},
	} {
		w, h, ok := webpSize(c.file)
		if !ok || w != c.w || h != c.h {
			t.Errorf("%s: %dx%d ok=%v, want %dx%d", c.name, w, h, ok, c.w, c.h)
		}
	}
	if _, _, ok := webpSize(encodePNG(t, 4, 4)); ok {
		t.Error("a PNG read as a WebP")
	}
}

func encodePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func encodeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func encodeGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := gif.Encode(&b, image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.Black}), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// tiffOrientation is a TIFF block whose first IFD holds one entry, the
// given orientation, as a camera writes it.
func tiffOrientation(orientation uint16, order binary.ByteOrder) []byte {
	tiff := make([]byte, 26)
	if order == binary.BigEndian {
		copy(tiff, "MM")
	} else {
		copy(tiff, "II")
	}
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], 8)       // the first IFD
	order.PutUint16(tiff[8:], 1)       // one entry
	order.PutUint16(tiff[10:], 0x0112) // Orientation
	order.PutUint16(tiff[12:], 3)      // SHORT
	order.PutUint32(tiff[14:], 1)      // one of them
	order.PutUint16(tiff[18:], orientation)
	return tiff
}

// withOrientation puts an EXIF block with the given orientation right after
// the JPEG's start marker, as a camera does.
func withOrientation(t *testing.T, jpg []byte, orientation uint16, order binary.ByteOrder) []byte {
	t.Helper()
	payload := append([]byte("Exif\x00\x00"), tiffOrientation(orientation, order)...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	seg = append(seg, payload...)
	out := append([]byte{}, jpg[:2]...)
	out = append(out, seg...)
	return append(out, jpg[2:]...)
}

// withPNGExif puts an eXIf chunk with the given orientation into a PNG,
// right after its header (before the picture's data, where browsers read
// it) or right before its end (after the data, where they do not).
func withPNGExif(t *testing.T, png []byte, orientation uint16, beforeData bool) []byte {
	t.Helper()
	data := tiffOrientation(orientation, binary.LittleEndian)
	chunk := make([]byte, 8, 12+len(data))
	binary.BigEndian.PutUint32(chunk, uint32(len(data)))
	copy(chunk[4:], "eXIf")
	chunk = append(chunk, data...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	at := len(png) - 12 // before IEND
	if beforeData {
		at = 8 + 12 + 13 // after the signature and the IHDR chunk
	}
	out := append([]byte{}, png[:at]...)
	out = append(out, chunk...)
	return append(out, png[at:]...)
}

// webpExtended is an extended WebP of w by h whose VP8X header says it
// carries EXIF, with an EXIF chunk holding the given orientation.
func webpExtended(w, h int, orientation uint16) []byte {
	vp8x := make([]byte, 10)
	vp8x[0] = 0x08 // EXIF
	vp8x[4], vp8x[5], vp8x[6] = byte(w-1), byte((w-1)>>8), byte((w-1)>>16)
	vp8x[7], vp8x[8], vp8x[9] = byte(h-1), byte((h-1)>>8), byte((h-1)>>16)
	chunk := func(kind string, body []byte) []byte {
		c := append([]byte(kind), 0, 0, 0, 0)
		binary.LittleEndian.PutUint32(c[4:], uint32(len(body)))
		c = append(c, body...)
		if len(body)%2 == 1 {
			c = append(c, 0)
		}
		return c
	}
	b := []byte("RIFF\x00\x00\x00\x00WEBP")
	b = append(b, chunk("VP8X", vp8x)...)
	b = append(b, chunk("VP8L", []byte{0x2f, 0, 0, 0, 0})...)
	b = append(b, chunk("EXIF", tiffOrientation(orientation, binary.BigEndian))...)
	return b
}

// webpLossless is the header of a lossless WebP of w by h.
func webpLossless(w, h int) []byte {
	b := []byte("RIFF\x00\x00\x00\x00WEBPVP8L\x00\x00\x00\x00\x2f")
	bits := make([]byte, 4)
	binary.LittleEndian.PutUint32(bits, uint32(w-1)|uint32(h-1)<<14)
	b = append(b, bits...)
	for len(b) < 40 {
		b = append(b, 0)
	}
	return b
}
