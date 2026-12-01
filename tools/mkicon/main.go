// Command mkicon draws the LOTUS logo (the lotus mark of the admin panel,
// internal/admin/ui/favicon.svg) and writes it as a Windows icon and a PNG:
//
//	go run ./tools/mkicon -ico installer/lotus.ico -png installer/lotus.png
//
// If the mark in favicon.svg changes, change the shapes here to match.
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

func main() {
	icoPath := flag.String("ico", "installer/lotus.ico", "icon file to write")
	pngPath := flag.String("png", "installer/lotus.png", "PNG file to write (512 pixels)")
	sysoPath := flag.String("syso", "", "also write a Windows (amd64) object file with the icon as a resource, which the Go linker puts into lotus.exe")
	flag.Parse()

	sizes := []int{16, 24, 32, 48, 64, 128, 256}
	var images [][]byte
	for _, s := range sizes {
		var buf bytes.Buffer
		if err := png.Encode(&buf, render(s)); err != nil {
			fail(err)
		}
		images = append(images, buf.Bytes())
	}
	if err := os.WriteFile(*icoPath, ico(sizes, images), 0o644); err != nil {
		fail(err)
	}
	if *sysoPath != "" {
		if err := os.WriteFile(*sysoPath, syso(sizes, images), 0o644); err != nil {
			fail(err)
		}
		fmt.Println("wrote", *sysoPath)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, render(512)); err != nil {
		fail(err)
	}
	if err := os.WriteFile(*pngPath, buf.Bytes(), 0o644); err != nil {
		fail(err)
	}
	fmt.Println("wrote", *icoPath, "and", *pngPath)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// ico packs PNG images into an ICO file (PNG entries are valid since Vista).
func ico(sizes []int, images [][]byte) []byte {
	var b bytes.Buffer
	le := binary.LittleEndian
	_ = binary.Write(&b, le, [3]uint16{0, 1, uint16(len(sizes))})
	offset := 6 + 16*len(sizes)
	for i, s := range sizes {
		w := byte(s)
		if s >= 256 {
			w = 0 // 0 means 256
		}
		b.Write([]byte{w, w, 0, 0})
		_ = binary.Write(&b, le, [2]uint16{1, 32}) // planes, bits per pixel
		_ = binary.Write(&b, le, uint32(len(images[i])))
		_ = binary.Write(&b, le, uint32(offset))
		offset += len(images[i])
	}
	for _, im := range images {
		b.Write(im)
	}
	return b.Bytes()
}

// syso builds a COFF object file (Windows, amd64) holding one .rsrc section
// with the icon images as RT_ICON resources and an RT_GROUP_ICON that lists
// them. Linking it into a Go program gives the .exe its icon. The resource
// tree is language-neutral and each data entry's address is relocated to the
// section (IMAGE_REL_AMD64_ADDR32NB), as the linker requires.
func syso(sizes []int, images [][]byte) []byte {
	le := binary.LittleEndian
	n := len(sizes)

	// Layout of the section, in order: root directory, the two name-level
	// directories, one language-level directory per resource, the data
	// entries, the data.
	const dirHdr, dirEnt, dataEnt = 16, 8, 16
	rootOff := 0
	l2IconOff := rootOff + dirHdr + 2*dirEnt
	l2GroupOff := l2IconOff + dirHdr + n*dirEnt
	l3Off := l2GroupOff + dirHdr + dirEnt // n icon dirs, then the group's
	l3Size := dirHdr + dirEnt
	entOff := l3Off + (n+1)*l3Size
	dataOff := entOff + (n+1)*dataEnt

	group := new(bytes.Buffer)
	_ = binary.Write(group, le, [3]uint16{0, 1, uint16(n)})
	for i, s := range sizes {
		w := byte(s)
		if s >= 256 {
			w = 0
		}
		group.Write([]byte{w, w, 0, 0})
		_ = binary.Write(group, le, [2]uint16{1, 32})
		_ = binary.Write(group, le, uint32(len(images[i])))
		_ = binary.Write(group, le, uint16(i+1)) // the RT_ICON id
	}
	blobs := append(append([][]byte(nil), images...), group.Bytes())
	offs := make([]int, len(blobs))
	pos := dataOff
	for i, b := range blobs {
		offs[i] = pos
		pos += (len(b) + 3) &^ 3
	}
	sec := make([]byte, pos)
	put32 := func(at int, v uint32) { le.PutUint32(sec[at:], v) }
	put16 := func(at int, v uint16) { le.PutUint16(sec[at:], v) }
	dir := func(at, ids int) { put16(at+14, uint16(ids)) } // NumberOfIdEntries
	const sub = 0x80000000

	// root: RT_ICON (3) and RT_GROUP_ICON (14), in id order
	dir(rootOff, 2)
	put32(rootOff+16, 3)
	put32(rootOff+20, sub|uint32(l2IconOff))
	put32(rootOff+24, 14)
	put32(rootOff+28, sub|uint32(l2GroupOff))
	// icons by id 1..n, then the group (id 1)
	dir(l2IconOff, n)
	for i := 0; i < n; i++ {
		put32(l2IconOff+16+i*8, uint32(i+1))
		put32(l2IconOff+16+i*8+4, sub|uint32(l3Off+i*l3Size))
	}
	dir(l2GroupOff, 1)
	put32(l2GroupOff+16, 1)
	put32(l2GroupOff+20, sub|uint32(l3Off+n*l3Size))
	// language level: one neutral entry each, pointing at a data entry
	var relocs []int // where a data entry's OffsetToData is
	for i := 0; i <= n; i++ {
		at := l3Off + i*l3Size
		dir(at, 1)
		put32(at+16, 0) // language: neutral
		put32(at+20, uint32(entOff+i*dataEnt))
		e := entOff + i*dataEnt
		put32(e, uint32(offs[i])) // becomes an address through the relocation
		put32(e+4, uint32(len(blobs[i])))
		relocs = append(relocs, e)
		copy(sec[offs[i]:], blobs[i])
	}

	// the COFF file: header, section header, data, relocations, symbols
	const fileHdr, secHdr, reloc, sym = 20, 40, 10, 18
	rawOff := fileHdr + secHdr
	relOff := rawOff + len(sec)
	symOff := relOff + len(relocs)*reloc
	var b bytes.Buffer
	_ = binary.Write(&b, le, uint16(0x8664)) // amd64
	_ = binary.Write(&b, le, uint16(1))      // one section
	_ = binary.Write(&b, le, uint32(0))      // time
	_ = binary.Write(&b, le, uint32(symOff))
	_ = binary.Write(&b, le, uint32(1)) // one symbol
	_ = binary.Write(&b, le, uint16(0)) // no optional header
	_ = binary.Write(&b, le, uint16(0))
	b.Write([]byte(".rsrc\x00\x00\x00"))
	_ = binary.Write(&b, le, uint32(0)) // virtual size
	_ = binary.Write(&b, le, uint32(0)) // virtual address
	_ = binary.Write(&b, le, uint32(len(sec)))
	_ = binary.Write(&b, le, uint32(rawOff))
	_ = binary.Write(&b, le, uint32(relOff))
	_ = binary.Write(&b, le, uint32(0)) // line numbers
	_ = binary.Write(&b, le, uint16(len(relocs)))
	_ = binary.Write(&b, le, uint16(0))
	_ = binary.Write(&b, le, uint32(0xC0000040)) // initialized data, read, write
	b.Write(sec)
	for _, at := range relocs {
		_ = binary.Write(&b, le, uint32(at))
		_ = binary.Write(&b, le, uint32(0)) // symbol 0: the section
		_ = binary.Write(&b, le, uint16(3)) // IMAGE_REL_AMD64_ADDR32NB
	}
	b.Write([]byte(".rsrc\x00\x00\x00"))
	_ = binary.Write(&b, le, uint32(0)) // value
	_ = binary.Write(&b, le, uint16(1)) // section 1
	_ = binary.Write(&b, le, uint16(0)) // type
	b.Write([]byte{3, 0})               // static, no aux symbols
	_ = binary.Write(&b, le, uint32(4)) // string table: just its size
	return b.Bytes()
}

// The logo is the mark of the admin panel (internal/admin/ui/favicon.svg), drawn
// here from the same numbers: a violet rounded square with a lotus of five
// petals on a water line. The shapes are in the SVG's 64x64 space; the group of
// the SVG is moved down by 2.
type pt struct{ x, y float64 }

type shape struct {
	poly []pt
	c    color.NRGBA
}

// cubic and quad flatten a Bezier curve into line segments (the start point is
// the caller's current point and is not repeated).
func cubic(p0, p1, p2, p3 pt) []pt {
	var out []pt
	for i := 1; i <= 24; i++ {
		t := float64(i) / 24
		u := 1 - t
		out = append(out, pt{
			u*u*u*p0.x + 3*u*u*t*p1.x + 3*u*t*t*p2.x + t*t*t*p3.x,
			u*u*u*p0.y + 3*u*u*t*p1.y + 3*u*t*t*p2.y + t*t*t*p3.y,
		})
	}
	return out
}

func quad(p0, p1, p2 pt) []pt {
	var out []pt
	for i := 1; i <= 24; i++ {
		t := float64(i) / 24
		u := 1 - t
		out = append(out, pt{u*u*p0.x + 2*u*t*p1.x + t*t*p2.x, u*u*p0.y + 2*u*t*p1.y + t*t*p2.y})
	}
	return out
}

// place rotates a shape around (32,50) by deg degrees and moves it into the
// picture (the SVG's translate(0 2)).
func place(poly []pt, deg float64) []pt {
	a := deg * math.Pi / 180
	s, c := math.Sin(a), math.Cos(a)
	out := make([]pt, len(poly))
	for i, p := range poly {
		dx, dy := p.x-32, p.y-50
		out[i] = pt{32 + dx*c - dy*s, 50 + dx*s + dy*c + 2}
	}
	return out
}

var (
	lotus = func() []shape {
		return []shape{
			{place(petalPath2(pt{14, 50}, pt{8, 36}, pt{8, 30}, pt{18, 32}, pt{26, 38}), -8), color.NRGBA{0xc4, 0xb5, 0xfd, 0xff}},
			{place(petalPath2(pt{50, 50}, pt{56, 36}, pt{56, 30}, pt{46, 32}, pt{38, 38}), 8), color.NRGBA{0xc4, 0xb5, 0xfd, 0xff}},
			{place(petalPath2(pt{20, 46}, pt{15, 33}, pt{17, 20}, pt{26, 25}, pt{32, 36}), 0), color.NRGBA{0xdd, 0xd6, 0xfe, 0xff}},
			{place(petalPath2(pt{44, 46}, pt{49, 33}, pt{47, 20}, pt{38, 25}, pt{32, 36}), 0), color.NRGBA{0xdd, 0xd6, 0xfe, 0xff}},
			{place(petalPath2(pt{23, 40}, pt{23, 24}, pt{32, 9}, pt{41, 24}, pt{41, 40}), 0), color.NRGBA{0xff, 0xff, 0xff, 0xff}},
			{place(waterLine(), 0), color.NRGBA{0xa7, 0x8b, 0xfa, 0xff}},
		}
	}()
)

// petalPath2 is the SVG path "M32 50 C c1 c2 end  C d1 d2 32 50Z": its first
// curve goes to end (the third point of the first curve), its second comes back.
// Here the arguments are: first curve's two control points and end, then the
// second curve's two control points (it ends at the start).
func petalPath2(c1, c2, end, d1, d2 pt) []pt {
	start := pt{32, 50}
	poly := []pt{start}
	poly = append(poly, cubic(start, c1, c2, end)...)
	poly = append(poly, cubic(end, d1, d2, start)...)
	return poly
}

// waterLine is "M10 53 Q32 61 54 53 Q32 57 10 53Z".
func waterLine() []pt {
	poly := []pt{{10, 53}}
	poly = append(poly, quad(pt{10, 53}, pt{32, 61}, pt{54, 53})...)
	poly = append(poly, quad(pt{54, 53}, pt{32, 57}, pt{10, 53})...)
	return poly
}

// inside is the even-odd point-in-polygon test.
func inside(poly []pt, x, y float64) bool {
	in := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		a, b := poly[i], poly[j]
		if (a.y > y) != (b.y > y) && x < (b.x-a.x)*(y-a.y)/(b.y-a.y)+a.x {
			in = !in
		}
	}
	return in
}

// sample returns the colour at a point given in picture fractions (0..1), or a
// zero alpha for transparent.
func sample(x, y float64) color.NRGBA {
	// rounded square background (rx 15 of 64), diagonal gradient #7c3aed to #5b21b6
	const r = 15.0 / 64
	dx := math.Max(math.Abs(x-0.5)-(0.5-r), 0)
	dy := math.Max(math.Abs(y-0.5)-(0.5-r), 0)
	if dx*dx+dy*dy > r*r {
		return color.NRGBA{}
	}
	t := (x + y) / 2
	out := color.NRGBA{
		uint8(0x7c + (0x5b-0x7c)*t), uint8(0x3a + (0x21-0x3a)*t), uint8(0xed + (0xb6-0xed)*t), 0xff,
	}
	for _, s := range lotus {
		if inside(s.poly, x*64, y*64) {
			out = s.c
		}
	}
	return out
}

// render draws the logo at size x size with 4x4 supersampling.
func render(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					c := sample((float64(px)+(float64(sx)+0.5)/ss)/float64(size), (float64(py)+(float64(sy)+0.5)/ss)/float64(size))
					al := float64(c.A) / 255
					r += float64(c.R) * al
					g += float64(c.G) * al
					b += float64(c.B) * al
					a += al
				}
			}
			n := float64(ss * ss)
			if a == 0 {
				continue
			}
			img.SetNRGBA(px, py, color.NRGBA{uint8(r / a), uint8(g / a), uint8(b / a), uint8(a / n * 255)})
		}
	}
	return img
}
