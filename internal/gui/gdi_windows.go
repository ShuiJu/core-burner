package gui

import (
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	gdi32               = windows.NewLazySystemDLL("gdi32.dll")
	gGetStockObject     = gdi32.NewProc("GetStockObject")
	gSelectObject       = gdi32.NewProc("SelectObject")
	gDeleteObject       = gdi32.NewProc("DeleteObject")
	gCreateFont         = gdi32.NewProc("CreateFontW")
	gSetDCBrushColor    = gdi32.NewProc("SetDCBrushColor")
	gSetDCPenColor      = gdi32.NewProc("SetDCPenColor")
	gSetTextColor       = gdi32.NewProc("SetTextColor")
	gSetBkMode          = gdi32.NewProc("SetBkMode")
	gRoundRect          = gdi32.NewProc("RoundRect")
	gSaveDC             = gdi32.NewProc("SaveDC")
	gRestoreDC          = gdi32.NewProc("RestoreDC")
	gIntersectClipRect  = gdi32.NewProc("IntersectClipRect")
	gTextExtent         = gdi32.NewProc("GetTextExtentExPointW")
	gTextExtentPoint    = gdi32.NewProc("GetTextExtentPoint32W")
	gCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	gCreateBitmap       = gdi32.NewProc("CreateCompatibleBitmap")
	gDeleteDC           = gdi32.NewProc("DeleteDC")
	gBitBlt             = gdi32.NewProc("BitBlt")
	gDrawText           = user32.NewProc("DrawTextW")
	gFillRect           = user32.NewProc("FillRect")
)

const (
	dtCenter      = 0x0001
	dtRight       = 0x0002
	dtVCenter     = 0x0004
	dtSingleLine  = 0x0020
	dtNoPrefix    = 0x0800
	dtEndEllipsis = 0x8000
)

type color uintptr

// Windows COLORREF uses 0x00BBGGRR, unlike the usual RGB notation.
func rgb(value uint32) color {
	return color((value&0xff0000)>>16 | value&0xff00 | (value&0xff)<<16)
}

func stock(id uintptr) uintptr {
	h, _, _ := gGetStockObject.Call(id)
	return h
}

var dcBrush, dcPen = stock(18), stock(19)

type fonts struct {
	title, section, data, control, body, small, compact uintptr
}

func newFonts(dpi uint32) fonts {
	face := wide("Microsoft YaHei UI")
	makeFont := func(size int, weight uintptr) uintptr {
		h, _, _ := gCreateFont.Call(uintptr(-scaled(size, dpi)), 0, 0, 0, weight,
			0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face))) // DEFAULT_CHARSET, CLEARTYPE_QUALITY
		return h
	}
	return fonts{
		title: makeFont(28, 700), section: makeFont(18, 700), data: makeFont(15, 700),
		control: makeFont(14, 400), body: makeFont(14, 600), small: makeFont(12, 400), compact: makeFont(11, 400),
	}
}

// Keep native single-line editing and center the child window inside its
// painted field. A GDI line extent includes the font's ascent and descent.
func (a *app) editLineHeight() int {
	dc, _, _ := uGetDC.Call(a.hwnd)
	if dc != 0 {
		defer uReleaseDC.Call(a.hwnd, dc)
		font := a.fonts.control
		if font == 0 {
			font = stock(17) // DEFAULT_GUI_FONT
		}
		if old, _, _ := gSelectObject.Call(dc, font); old != 0 {
			defer gSelectObject.Call(dc, old)
			glyph := uint16('M')
			var size point
			if ok, _, _ := gTextExtentPoint.Call(dc, uintptr(unsafe.Pointer(&glyph)), 1, uintptr(unsafe.Pointer(&size))); ok != 0 && size.y > 0 {
				return int(size.y)
			}
		}
	}
	return a.px(20)
}

func (f fonts) close() {
	for _, h := range [...]uintptr{f.title, f.section, f.data, f.control, f.body, f.small, f.compact} {
		if h != 0 {
			gDeleteObject.Call(h)
		}
	}
}

type backBuffer struct {
	dc, bitmap, original uintptr
	width, height        int
}

func (b *backBuffer) draw(a *app, target uintptr, width, height int) {
	if width <= 0 || height <= 0 || target == 0 {
		return
	}
	if b.width != width || b.height != height {
		b.close()
		b.dc, _, _ = gCreateCompatibleDC.Call(target)
		if b.dc != 0 {
			b.bitmap, _, _ = gCreateBitmap.Call(target, uintptr(width), uintptr(height))
			if b.bitmap != 0 {
				b.original, _, _ = gSelectObject.Call(b.dc, b.bitmap)
			}
		}
		if b.original == 0 {
			b.close()
			a.render(target)
			return
		}
		b.width, b.height = width, height
	}
	a.render(b.dc)
	if ok, _, _ := gBitBlt.Call(target, 0, 0, uintptr(width), uintptr(height), b.dc, 0, 0, 0x00cc0020); ok == 0 { // SRCCOPY
		a.render(target)
	}
}

func (b *backBuffer) close() {
	if b.original != 0 {
		gSelectObject.Call(b.dc, b.original)
	}
	if b.dc != 0 {
		gDeleteDC.Call(b.dc)
	}
	if b.bitmap != 0 {
		gDeleteObject.Call(b.bitmap)
	}
	*b = backBuffer{}
}

// A painter's GDI state cache is local to one saved device context. Its
// primitives take device coordinates so DRAWITEM never scales its bounds twice.
type painter struct {
	dc, font        uintptr
	brush, pen, ink color
}

func newPainter(dc uintptr) painter {
	gSetBkMode.Call(dc, 1) // TRANSPARENT
	gSelectObject.Call(dc, dcBrush)
	gSelectObject.Call(dc, dcPen)
	return painter{dc: dc, brush: ^color(0), pen: ^color(0), ink: ^color(0)}
}

func (p *painter) useBrush(c color) {
	if c != p.brush {
		gSetDCBrushColor.Call(p.dc, uintptr(c))
		p.brush = c
	}
}

func (p *painter) useFont(font uintptr) {
	if font != 0 && p.font != font {
		gSelectObject.Call(p.dc, font)
		p.font = font
	}
}

func (p *painter) fill(r rect, c color) {
	if r.right <= r.left || r.bottom <= r.top {
		return
	}
	p.useBrush(c)
	gFillRect.Call(p.dc, uintptr(unsafe.Pointer(&r)), dcBrush)
}

func (p *painter) round(r rect, diameter int, fill, border color) {
	if r.right <= r.left || r.bottom <= r.top {
		return
	}
	p.useBrush(fill)
	if border != p.pen {
		gSetDCPenColor.Call(p.dc, uintptr(border))
		p.pen = border
	}
	d := uintptr(min(diameter, int(r.right-r.left), int(r.bottom-r.top)))
	gRoundRect.Call(p.dc, uintptr(r.left), uintptr(r.top), uintptr(r.right), uintptr(r.bottom), d, d)
}

func (p *painter) label(r rect, value string, font uintptr, c color, align uintptr) {
	var buf [128]uint16
	p.drawText(r, appendWide(buf[:0], value), font, c, dtSingleLine|dtVCenter|align)
}

func appendWide(dst []uint16, s string) []uint16 {
	for _, r := range s {
		if r > 0xffff {
			first, second := utf16.EncodeRune(r)
			dst = append(dst, uint16(first), uint16(second))
		} else {
			dst = append(dst, uint16(r))
		}
	}
	return dst
}

func (p *painter) drawText(r rect, units []uint16, font uintptr, c color, flags uintptr) {
	if len(units) == 0 || r.right <= r.left || r.bottom <= r.top {
		return
	}
	p.useFont(font)
	if c != p.ink {
		gSetTextColor.Call(p.dc, uintptr(c))
		p.ink = c
	}
	gDrawText.Call(p.dc, uintptr(unsafe.Pointer(&units[0])), uintptr(len(units)), uintptr(unsafe.Pointer(&r)), flags|dtNoPrefix)
}

func (p *painter) fitting(units []uint16, width int32, font uintptr) int {
	if len(units) == 0 || width <= 0 {
		return 0
	}
	p.useFont(font)
	var count int32
	var size point // Win32 SIZE has the same layout as POINT.
	gTextExtent.Call(p.dc, uintptr(unsafe.Pointer(&units[0])), uintptr(len(units)), uintptr(width),
		uintptr(unsafe.Pointer(&count)), 0, uintptr(unsafe.Pointer(&size)))
	return int(count)
}

// Adaptive labels keep normal names on one line; long labels can wrap even if
// the text is an unbroken filename (which DrawText's word wrap does not handle).
func (p *painter) adaptive(r rect, value string, font, compact uintptr, c color) {
	var buf [224]uint16
	units := appendWide(buf[:0], value)
	width := r.right - r.left
	for _, face := range [...]uintptr{font, compact} {
		if p.fitting(units, width, face) == len(units) {
			p.drawText(r, units, face, c, dtSingleLine|dtVCenter)
			return
		}
	}
	cut := p.fitting(units, width, compact)
	if cut <= 0 {
		return
	}
	// Prefer a nearby delimiter; do not break a UTF-16 surrogate pair.
	if units[cut-1] >= 0xd800 && units[cut-1] <= 0xdbff {
		cut--
	}
	for i := cut - 1; i >= max(0, cut-12); i-- {
		if units[i] == ' ' || units[i] == '_' || units[i] == '-' {
			cut = i + 1
			break
		}
	}
	top, bottom := r, r
	top.bottom = (r.top + r.bottom) / 2
	bottom.top = top.bottom
	p.drawText(top, units[:cut], compact, c, dtSingleLine|dtVCenter)
	p.drawText(bottom, units[cut:], compact, c, dtSingleLine|dtVCenter|dtEndEllipsis)
}
