package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"

	ipp "github.com/OpenPrinting/goipp"
)

// Apple Raster and PWG Raster share their scan-line encoding. Only negotiate
// modes we can transfer without resampling or changing pixel values.
type rasterMode struct {
	dpi   []uint32
	color bool
}

func (c *capabilities) offerRaster(a ipp.Attributes) {
	types := values(a, "pwg-raster-document-type-supported")
	if !slices.Contains(types, "sgray_8") {
		return
	}
	mode := &rasterMode{color: c.Color && slices.Contains(types, "srgb_8")}
	for _, a := range a {
		if a.Name != "pwg-raster-document-resolution-supported" {
			continue
		}
		for _, v := range a.Values {
			r, ok := v.V.(ipp.Resolution)
			if ok && r.Units == ipp.UnitsDpi && r.Xres == r.Yres && r.Xres >= 100 && r.Xres <= 2400 {
				mode.dpi = append(mode.dpi, uint32(r.Xres))
			}
		}
	}
	if len(mode.dpi) == 0 {
		return
	}
	slices.Sort(mode.dpi)
	mode.dpi = slices.Compact(mode.dpi)
	var rs []string
	for _, dpi := range mode.dpi {
		rs = append(rs, strconv.Itoa(int(dpi)))
	}
	keywords := []string{"V1.4", "W8", "RS" + strings.Join(rs, "-")}
	if mode.color {
		keywords = append(keywords, "SRGB24")
	}
	if c.Duplex && first(a, "pwg-raster-document-sheet-back") == "normal" {
		keywords = append(keywords, "DM1")
	}
	c.raster = mode
	c.Convert = true
	c.urf = strings.Join(keywords, ",")
	c.Formats = append(c.Formats, "image/urf")
}

var errRaster = errors.New("invalid or unsupported Apple Raster document")

// Read one page header or one compressed row at a time. No page bitmap, disk
// spool, or background goroutine is needed even for a multi-page color job.
type rasterReader struct {
	in                                 *bufio.Reader
	mode                               *rasterMode
	pending, row                       []byte
	pages, page, width, left, channels int
}

func newRasterReader(src io.Reader, mode *rasterMode) (*rasterReader, error) {
	r := &rasterReader{in: bufio.NewReaderSize(src, 32<<10), mode: mode}
	var file [12]byte
	if _, err := io.ReadFull(r.in, file[:]); err != nil || string(file[:8]) != "UNIRAST\x00" {
		return nil, errRaster
	}
	count := binary.BigEndian.Uint32(file[8:])
	if count > 100000 {
		return nil, errRaster
	}
	r.pages = int(count)
	if err := r.nextPage(); err != nil {
		return nil, errRaster
	}
	return r, nil
}

func (r *rasterReader) nextPage() error {
	var a [32]byte
	if _, err := io.ReadFull(r.in, a[:]); err != nil {
		if err == io.EOF && (r.pages == 0 || r.page == r.pages) {
			return io.EOF
		}
		return errRaster
	}
	r.page++
	be := binary.BigEndian
	width, height, dpi := be.Uint32(a[12:]), be.Uint32(a[16:]), be.Uint32(a[20:])
	if (r.pages != 0 && r.page > r.pages) || width == 0 || height == 0 || width > 65535 || height > 65535 || !slices.Contains(r.mode.dpi, dpi) {
		return errRaster
	}
	space := uint32(18) // sGray
	switch {
	case a[0] == 8 && a[1] == 0:
		r.channels = 1
	case a[0] == 24 && a[1] == 1 && r.mode.color:
		r.channels = 3
		space = 19 // sRGB
	default:
		return errRaster
	}
	r.width, r.left = int(width), int(height)
	// PWG 5102.4: 1796-byte page header, network byte order. Reserved
	// fields stay zero. The sync word appears only before the first page.
	var h [1796]byte
	copy(h[:], "PwgRaster")
	put := func(offset int, value uint32) { be.PutUint32(h[offset:], value) }
	if a[2] >= 2 {
		put(272, 1)
	} // duplex
	put(276, dpi)
	put(280, dpi)
	put(324, uint32(a[5])) // media position
	put(340, 1)            // copies
	put(352, width*72/dpi)
	put(356, height*72/dpi)
	if a[2] == 2 {
		put(368, 1)
	} // tumble
	put(372, width)
	put(376, height)
	put(384, 8)
	put(388, uint32(a[0]))
	put(392, width*uint32(r.channels))
	put(400, space)
	put(420, uint32(r.channels))
	put(452, uint32(r.pages))
	put(456, 1)
	put(460, 1) // total pages and transforms
	put(472, width)
	put(476, height)
	put(480, 0xffffff)
	put(484, uint32(a[3]))
	if r.page == 1 {
		r.pending = append([]byte("RaS2"), h[:]...)
	} else {
		r.pending = h[:]
	}
	return nil
}

func (r *rasterReader) nextRow() error {
	repeat, err := r.in.ReadByte()
	if err != nil || int(repeat) >= r.left {
		return errRaster
	}
	r.left -= int(repeat) + 1
	r.row = append(r.row[:0], repeat)
	for pixels := r.width; pixels > 0; {
		code, err := r.in.ReadByte()
		if err != nil {
			return errRaster
		}
		r.row = append(r.row, code)
		if code == 128 {
			break
		} // white fill to end of row
		run, bytes := int(code)+1, r.channels
		if code > 128 {
			run = 257 - int(code)
			bytes = run * r.channels
		}
		if run > pixels {
			return errRaster
		}
		pixels -= run
		start := len(r.row)
		r.row = append(r.row, make([]byte, bytes)...)
		if _, err = io.ReadFull(r.in, r.row[start:]); err != nil {
			return errRaster
		}
	}
	r.pending = r.row
	return nil
}

func (r *rasterReader) Read(dst []byte) (int, error) {
	n := 0
	for n < len(dst) {
		if len(r.pending) == 0 {
			var err error
			if r.left == 0 {
				err = r.nextPage()
			} else {
				err = r.nextRow()
			}
			if err != nil {
				return n, err
			}
		}
		copied := copy(dst[n:], r.pending)
		r.pending = r.pending[copied:]
		n += copied
	}
	return n, nil
}
