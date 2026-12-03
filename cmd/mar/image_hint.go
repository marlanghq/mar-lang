package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	_ "image/gif"  // registers GIF with image.DecodeConfig
	_ "image/jpeg" // registers JPEG with image.DecodeConfig
	_ "image/png"  // registers PNG with image.DecodeConfig
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mar/internal/ast"
	"mar/internal/jsserve"
	"mar/internal/project"
	"mar/internal/typecheck"
)

// imageHint is an image whose picture is a file in the project's public/
// folder and that has no `size`, so the page moves when the picture arrives
// (ADR 0043). Suggest is the attribute that keeps its place, spelled the way
// the module reaches UI: `size (px 1600) (px 900)` or `UI.size (UI.px 1600) ...`.
type imageHint struct {
	File    string // the module's path, as `mar check` was pointed at it
	Line    int
	Src     string
	Suggest string
}

// imageSizeHints finds the images `mar check` points out. It only names an
// image it is sure of: a direct `image attrs { src = "/...", ... }` whose
// attrs are a list it can read in full, whose src is a literal path to a
// file that exists in public/, and whose picture's size it can read. An
// attr list built elsewhere, a src worked out at run time or a remote
// picture is left alone, since there is no line to suggest for it.
func imageSizeHints(proj *project.Project) []imageHint {
	publicDir := filepath.Join(proj.Root, "public")
	var hints []imageHint
	for _, name := range proj.Order {
		m := proj.Modules[name]
		if m == nil || m.AST == nil {
			continue
		}
		names := uiNamesOf(proj, m.AST)
		var walk func(e ast.Expr, local scope)
		walk = func(e ast.Expr, local scope) {
			if h, ok := names.unsizedPublicImage(e, local, publicDir); ok {
				h.File = m.Path
				hints = append(hints, h)
			}
			switch n := e.(type) {
			case *ast.ELambda:
				walk(n.Body, local.with(n.Params...))
				return
			case *ast.ECase:
				walk(n.Subject, local)
				for _, b := range n.Branches {
					walk(b.Body, local.with(b.Pattern))
				}
				return
			case *ast.ELet:
				// A let's names are in scope in every binding's body and in
				// the let's own body.
				var bound []ast.Pattern
				for _, b := range n.Bindings {
					bound = append(bound, b.Pattern)
				}
				inner := local.with(bound...)
				for _, b := range n.Bindings {
					walk(b.Body, inner)
				}
				walk(n.Body, inner)
				return
			}
			ast.EachChild(e, func(c ast.Expr) { walk(c, local) })
		}
		for _, d := range m.AST.Decls {
			if v, ok := d.(*ast.ValueDecl); ok {
				walk(v.Body, scope{}.with(v.Params...))
			}
		}
	}
	sort.SliceStable(hints, func(i, j int) bool {
		if hints[i].File != hints[j].File {
			return hints[i].File < hints[j].File
		}
		return hints[i].Line < hints[j].Line
	})
	return hints
}

// scope is the names bound inside a declaration at one point of its body
// (its parameters, a lambda's, a let's, a case branch's), which hide a name
// of the same spelling from anywhere else.
type scope map[string]bool

// with is the scope inside the given patterns: s plus every name they bind.
func (s scope) with(patterns ...ast.Pattern) scope {
	var names []string
	for _, p := range patterns {
		names = appendPatternNames(names, p)
	}
	if len(names) == 0 {
		return s
	}
	inner := make(scope, len(s)+len(names))
	for n := range s {
		inner[n] = true
	}
	for _, n := range names {
		inner[n] = true
	}
	return inner
}

func appendPatternNames(names []string, p ast.Pattern) []string {
	switch q := p.(type) {
	case *ast.PVar:
		names = append(names, q.Name)
	case *ast.PRecord:
		names = append(names, q.Fields...)
	case *ast.PCtor:
		for _, a := range q.Args {
			names = appendPatternNames(names, a)
		}
	case *ast.PTuple:
		for _, m := range q.Members {
			names = appendPatternNames(names, m)
		}
	case *ast.PList:
		for _, el := range q.Elements {
			names = appendPatternNames(names, el)
		}
	case *ast.PCons:
		names = appendPatternNames(names, q.Head)
		names = appendPatternNames(names, q.Tail)
	}
	return names
}

// uiNames is how one module reaches the UI module: `UI.image` always, and
// bare the names whose binding is UI's.
type uiNames struct {
	bare map[string]bool
}

// uiNamesOf works out which bare names of the module are UI's, the way the
// compiler binds them: its imports in order, each binding the names it
// exposes, a later import taking a name over from an earlier one, and the
// module's own top-level values over all of them.
func uiNamesOf(proj *project.Project, m *ast.Module) uiNames {
	from := map[string]string{}
	for _, imp := range m.Imports {
		mod := strings.Join(imp.Module, ".")
		exports := moduleExports(proj, mod)
		if imp.Exposing.All {
			for n := range exports {
				from[n] = mod
			}
		}
		for _, item := range imp.Exposing.Items {
			if exports[item.Name] {
				from[item.Name] = mod
			}
		}
	}
	for _, d := range m.Decls {
		if v, ok := d.(*ast.ValueDecl); ok {
			from[v.Name] = ""
		}
	}
	u := uiNames{bare: map[string]bool{}}
	for n, mod := range from {
		if mod == "UI" {
			u.bare[n] = true
		}
	}
	return u
}

// moduleExports is the set of values `import mod exposing (..)` brings in:
// a library module's whole vocabulary, or every top-level value of a module
// of the project. A project file that takes a library module's name (a
// UI.mar of the app's own widgets) is never loaded by what runs the app,
// which always reaches the library for it, so the library's names are the
// ones that count.
func moduleExports(proj *project.Project, mod string) map[string]bool {
	out := map[string]bool{}
	for n := range typecheck.BaseEnv().ExportsOf(mod) {
		out[n] = true
	}
	if len(out) > 0 {
		return out
	}
	if lm := proj.Modules[mod]; lm != nil {
		for n := range lm.ValueTypes {
			out[n] = true
		}
	}
	return out
}

// uiName answers the UI name e refers to, or "" when it is not one of UI's.
func (u uiNames) uiName(e ast.Expr, local scope) string {
	switch n := e.(type) {
	case *ast.EVar:
		if u.bare[n.Name] && !local[n.Name] {
			return n.Name
		}
	case *ast.EQualified:
		if strings.Join(n.Module, ".") == "UI" {
			return n.Name
		}
	}
	return ""
}

// spell writes a UI name the way the module reaches it at that point.
func (u uiNames) spell(name string, local scope) string {
	if u.bare[name] && !local[name] {
		return name
	}
	return "UI." + name
}

// imageAttrsWithoutSize are the image attributes that leave its size to the
// picture, and next to which the picture's own size keeps the same box. An
// attr list holding anything else (a name defined elsewhere, a list built by
// a function) may well carry a size, so it is not judged. Nor is `height`:
// under `height fill` the box can be there before the picture, and a frame
// gives it the frame's width where the picture would have given another
// (ADR 0043), so the size line would change the image instead of keeping it.
var imageAttrsWithoutSize = map[string]bool{"fit": true, "cover": true, "width": true}

// unsizedPublicImage answers the hint for e when e is an image call the
// check is sure of (see imageSizeHints).
func (u uiNames) unsizedPublicImage(e ast.Expr, local scope, publicDir string) (imageHint, bool) {
	outer, ok := e.(*ast.EApp)
	if !ok {
		return imageHint{}, false
	}
	inner, ok := outer.Fn.(*ast.EApp)
	if !ok || u.uiName(inner.Fn, local) != "image" {
		return imageHint{}, false
	}
	attrs, ok := inner.Arg.(*ast.EList)
	if !ok {
		return imageHint{}, false
	}
	for _, a := range attrs.Elements {
		head := a
		for {
			app, ok := head.(*ast.EApp)
			if !ok {
				break
			}
			head = app.Fn
		}
		if !imageAttrsWithoutSize[u.uiName(head, local)] {
			return imageHint{}, false
		}
	}
	rec, ok := outer.Arg.(*ast.ERecord)
	if !ok {
		return imageHint{}, false
	}
	var src string
	for _, f := range rec.Fields {
		if s, ok := f.Value.(*ast.EString); ok && f.Name == "src" {
			src = s.Value
		}
	}
	file, ok := publicFile(publicDir, src)
	if !ok {
		return imageHint{}, false
	}
	w, h, ok := pictureSize(file)
	if !ok {
		return imageHint{}, false
	}
	return imageHint{
		Line: inner.Fn.Position().Line,
		Src:  src,
		Suggest: fmt.Sprintf("%s (%s %d) (%s %d)",
			u.spell("size", local), u.spell("px", local), w, u.spell("px", local), h),
	}, true
}

// publicFile maps a root-relative src ("/img/hero.png") to the file in
// public/ the app serves for it, when there is one: the server's own answer
// (jsserve.PublicFile), so a dotfile or a path under a prefix the runtime
// owns, which never arrive, are not taken for pictures.
func publicFile(publicDir, src string) (string, bool) {
	if !strings.HasPrefix(src, "/") || strings.HasPrefix(src, "//") {
		return "", false
	}
	if i := strings.IndexAny(src, "?#"); i >= 0 {
		src = src[:i]
	}
	p, err := url.PathUnescape(src)
	if err != nil {
		return "", false
	}
	file, ok := jsserve.PublicFile(publicDir, p)
	if !ok {
		return "", false
	}
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return file, true
}

// pictureSize reads a picture's size as a browser and the phone show it:
// PNG, JPEG, GIF and WebP, turned by its EXIF orientation, so a photo taken
// upright reads upright (orientations 5 to 8 swap the sides). A WebP that
// says it is turned on its side is left alone: Chrome draws it as stored,
// Safari and the phone turn it, so no one size is right on both.
func pictureSize(file string) (int, int, bool) {
	f, err := os.Open(file)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	// The header, and the EXIF block of a JPEG or a PNG, sit in the first
	// bytes; the rest of the file stays unread unless DecodeConfig needs it.
	head := make([]byte, 128*1024)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return 0, 0, false
	}
	head = head[:n]
	if w, h, ok := webpSize(head); ok {
		if o, known := webpOrientation(head); !known || o >= 5 {
			return 0, 0, false
		}
		return w, h, true
	}
	cfg, format, err := image.DecodeConfig(io.MultiReader(bytes.NewReader(head), f))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	orientation := 1
	switch format {
	case "jpeg":
		orientation = jpegOrientation(head)
	case "png":
		orientation = pngOrientation(head)
	}
	if orientation >= 5 {
		return cfg.Height, cfg.Width, true
	}
	return cfg.Width, cfg.Height, true
}

// webpSize reads the canvas size from a WebP header (VP8X, VP8 or VP8L).
func webpSize(b []byte) (int, int, bool) {
	if len(b) < 30 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return 0, 0, false
	}
	switch string(b[12:16]) {
	case "VP8X":
		w := 1 + (int(b[24]) | int(b[25])<<8 | int(b[26])<<16)
		h := 1 + (int(b[27]) | int(b[28])<<8 | int(b[29])<<16)
		return w, h, true
	case "VP8 ":
		if b[23] != 0x9d || b[24] != 0x01 || b[25] != 0x2a {
			return 0, 0, false
		}
		w := int(binary.LittleEndian.Uint16(b[26:28]) & 0x3fff)
		h := int(binary.LittleEndian.Uint16(b[28:30]) & 0x3fff)
		return w, h, w > 0 && h > 0
	case "VP8L":
		if b[20] != 0x2f {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(b[21:25])
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, true
	}
	return 0, 0, false
}

// pngOrientation reads the EXIF orientation (1 to 8) from a PNG's eXIf
// chunk, 1 when there is none. Browsers only honor an eXIf chunk that comes
// before the picture's data (the first IDAT), so one after it is none.
func pngOrientation(b []byte) int {
	if len(b) < 8 || string(b[:8]) != "\x89PNG\r\n\x1a\n" {
		return 1
	}
	for i := 8; i+8 <= len(b); {
		size := int(binary.BigEndian.Uint32(b[i:]))
		kind := string(b[i+4 : i+8])
		if kind == "IDAT" || size < 0 || i+8+size > len(b) {
			return 1
		}
		if kind == "eXIf" {
			return exifOrientation(b[i+8 : i+8+size])
		}
		i += 12 + size // length, type, data, CRC
	}
	return 1
}

// webpOrientation reads the EXIF orientation of an extended WebP (one whose
// VP8X header says it carries EXIF). known is false when the header says so
// but the EXIF chunk is not in the bytes read.
func webpOrientation(b []byte) (orientation int, known bool) {
	if len(b) < 21 || string(b[12:16]) != "VP8X" || b[20]&0x08 == 0 {
		return 1, true
	}
	for i := 12; i+8 <= len(b); {
		size := int(binary.LittleEndian.Uint32(b[i+4:]))
		if size < 0 || i+8+size > len(b) {
			return 0, false
		}
		if string(b[i:i+4]) == "EXIF" {
			tiff := b[i+8 : i+8+size]
			if len(tiff) >= 6 && string(tiff[:6]) == "Exif\x00\x00" {
				tiff = tiff[6:]
			}
			return exifOrientation(tiff), true
		}
		i += 8 + size + size%2 // chunks are padded to an even length
	}
	return 0, false
}

// jpegOrientation reads the EXIF orientation (1 to 8) from a JPEG's first
// bytes, 1 when there is none.
func jpegOrientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(b) {
		if b[i] != 0xFF {
			return 1
		}
		marker := b[i+1]
		switch {
		case marker == 0xFF: // fill byte
			i++
			continue
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7): // no length
			i += 2
			continue
		case marker == 0xDA || marker == 0xD9: // the picture starts: no EXIF before it
			return 1
		}
		size := int(b[i+2])<<8 | int(b[i+3])
		if size < 2 || i+2+size > len(b) {
			return 1
		}
		seg := b[i+4 : i+2+size]
		if marker == 0xE1 && len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" {
			return exifOrientation(seg[6:])
		}
		i += 2 + size
	}
	return 1
}

// exifOrientation reads tag 0x0112 from the first IFD of a TIFF block.
func exifOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(t[2:4]) != 42 {
		return 1
	}
	ifd := int(order.Uint32(t[4:8]))
	if ifd < 8 || ifd+2 > len(t) {
		return 1
	}
	count := int(order.Uint16(t[ifd:]))
	for k := 0; k < count; k++ {
		e := ifd + 2 + 12*k
		if e+12 > len(t) {
			return 1
		}
		if order.Uint16(t[e:]) == 0x0112 {
			if v := int(order.Uint16(t[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// printImageSizeHints tells, for each image the check found, where it is and
// the line that keeps its place. A warning, not an error: the app works, it
// only moves as its pictures arrive.
func printImageSizeHints(hints []imageHint) {
	for _, h := range hints {
		fprintWarn("%s:%d: the image %s has no %s,\n"+
			"      so the page moves when it arrives.",
			colorMagenta(h.File), h.Line, colorCyan(h.Src), colorCyan("size"))
		fprintHint("add the picture's own size to the image's list, and its\n"+
			"      place is kept before it arrives:\n"+
			"        %s", colorCyan(h.Suggest))
	}
}
