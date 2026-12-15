package ulink

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
)

const (
	defaultScreenshotMaxWidth = 1600
	maxScreenshotWidth        = 4096
	minScreenshotWidth        = 64
	defaultScreenshotQuality  = 75
	maxScreenshotBytes        = 1536 * 1024 // 1.5 MiB
	maxScreenshotDimension    = 8192
	maxScreenshotPixels       = 40_000_000
	maxScreenshotInputBytes   = 64 * 1024 * 1024
)

// ScreenshotImage is a bounded JPEG representation of a captured PNG.
type ScreenshotImage struct {
	JPEG           []byte
	Width          int
	Height         int
	OriginalWidth  int
	OriginalHeight int
	OriginalBytes  int
	Quality        int
	MIMEType       string
}

// compressScreenshotPNG decodes a PNG screenshot, downscales it to at most
// maxWidth pixels wide (bilinear, pure stdlib), and encodes JPEG within
// maxScreenshotBytes. It never returns an image larger than that cap.
func compressScreenshotPNG(pngBytes []byte, maxWidth, quality int) (*ScreenshotImage, error) {
	if len(pngBytes) == 0 {
		return nil, fmt.Errorf("empty screenshot")
	}
	if maxWidth <= 0 {
		maxWidth = defaultScreenshotMaxWidth
	}
	if maxWidth > maxScreenshotWidth {
		maxWidth = maxScreenshotWidth
	}
	if maxWidth < minScreenshotWidth {
		maxWidth = minScreenshotWidth
	}
	if quality <= 0 {
		quality = defaultScreenshotQuality
	}
	if quality > 95 {
		quality = 95
	}
	if quality < 10 {
		quality = 10
	}

	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil {
		return nil, fmt.Errorf("decode screenshot header: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxScreenshotDimension || cfg.Height > maxScreenshotDimension {
		return nil, fmt.Errorf("unsupported screenshot dimensions %dx%d", cfg.Width, cfg.Height)
	}
	if cfg.Width*cfg.Height > maxScreenshotPixels {
		return nil, fmt.Errorf("screenshot too large: %dx%d pixels", cfg.Width, cfg.Height)
	}
	src, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return nil, fmt.Errorf("decode screenshot: %w", err)
	}
	sb := src.Bounds()
	origW, origH := sb.Dx(), sb.Dy()
	out := &ScreenshotImage{
		OriginalWidth: origW, OriginalHeight: origH, OriginalBytes: len(pngBytes),
		MIMEType: "image/jpeg",
	}

	targetW, targetH := scaledSize(origW, origH, maxWidth)
	// Cache the scaled bitmap: reducing JPEG quality must not redo the
	// (relatively expensive) bilinear resize each iteration.
	var cached image.Image
	cachedW, cachedH := -1, -1
	// Try the requested quality first, then progressively lower quality.
	// The final fallback shrinks dimensions if noise-like content cannot fit.
	for attempt := 0; attempt < 12; attempt++ {
		img := src
		if targetW != origW || targetH != origH {
			if cached == nil || cachedW != targetW || cachedH != targetH {
				cached = scaleBilinear(src, targetW, targetH)
				cachedW, cachedH = targetW, targetH
			}
			img = cached
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, fmt.Errorf("encode screenshot jpeg: %w", err)
		}
		if buf.Len() <= maxScreenshotBytes {
			out.JPEG = buf.Bytes()
			out.Width, out.Height, out.Quality = targetW, targetH, quality
			return out, nil
		}
		// First reduce quality down to 20; then shrink the image.
		if quality > 20 {
			quality -= 10
			if quality < 20 {
				quality = 20
			}
			continue
		}
		if targetW <= minScreenshotWidth {
			break
		}
		targetW = int(math.Round(float64(targetW) * 0.82))
		if targetW < minScreenshotWidth {
			targetW = minScreenshotWidth
		}
		targetH = int(math.Round(float64(origH) * float64(targetW) / float64(origW)))
		if targetH < 1 {
			targetH = 1
		}
	}
	return nil, fmt.Errorf("could not fit screenshot under %d bytes", maxScreenshotBytes)
}

func scaledSize(w, h, maxWidth int) (int, int) {
	if w <= maxWidth {
		return w, h
	}
	nw := maxWidth
	nh := int(math.Round(float64(h) * float64(nw) / float64(w)))
	if nh < 1 {
		nh = 1
	}
	return nw, nh
}

// scaleBilinear resizes src to dstW×dstH with bilinear interpolation. Pure
// stdlib so we don't add golang.org/x/image to go.mod for one tool.
func scaleBilinear(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(sw) / float64(dstW)
	yRatio := float64(sh) / float64(dstH)
	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		if y0 >= sh-1 {
			y0 = sh - 2
			if y0 < 0 {
				y0 = 0
			}
		}
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		fy := sy - float64(y0)
		if fy < 0 {
			fy = 0
		}
		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			if x0 >= sw-1 {
				x0 = sw - 2
				if x0 < 0 {
					x0 = 0
				}
			}
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			fx := sx - float64(x0)
			if fx < 0 {
				fx = 0
			}
			r00, g00, b00, a00 := src.At(sb.Min.X+x0, sb.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := src.At(sb.Min.X+x1, sb.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := src.At(sb.Min.X+x0, sb.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := src.At(sb.Min.X+x1, sb.Min.Y+y1).RGBA()
			// RGBA() returns 16-bit alpha-premultiplied values. The screenshots
			// are opaque, so treating the four channels as straight values gives
			// the right result and is cheap.
			r := lerp2(r00, r10, r01, r11, fx, fy) >> 8
			g := lerp2(g00, g10, g01, g11, fx, fy) >> 8
			bl := lerp2(b00, b10, b01, b11, fx, fy) >> 8
			a := lerp2(a00, a10, a01, a11, fx, fy) >> 8
			i := y*dst.Stride + x*4
			dst.Pix[i] = uint8(r)
			dst.Pix[i+1] = uint8(g)
			dst.Pix[i+2] = uint8(bl)
			dst.Pix[i+3] = uint8(a)
		}
	}
	return dst
}

func lerp2(v00, v10, v01, v11 uint32, fx, fy float64) uint32 {
	top := float64(v00)*(1-fx) + float64(v10)*fx
	bot := float64(v01)*(1-fx) + float64(v11)*fx
	v := top*(1-fy) + bot*fy
	if v < 0 {
		v = 0
	}
	if v > 65535 {
		v = 65535
	}
	return uint32(v)
}
