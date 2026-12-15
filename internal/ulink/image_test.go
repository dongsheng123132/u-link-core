package ulink

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int, noisy bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var seed uint32 = 0x12345678
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if noisy {
				seed ^= seed << 13
				seed ^= seed >> 17
				seed ^= seed << 5
				img.SetRGBA(x, y, color.RGBA{uint8(seed), uint8(seed >> 8), uint8(seed >> 16), 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{uint8(x), uint8(y), 80, 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCompressScreenshotDownscalesAndReturnsJPEG(t *testing.T) {
	pngBytes := makeTestPNG(t, 800, 600, false)
	shot, err := compressScreenshotPNG(pngBytes, 400, 75)
	if err != nil {
		t.Fatal(err)
	}
	if shot.Width != 400 || shot.Height != 300 {
		t.Fatalf("target size = %dx%d, want 400x300", shot.Width, shot.Height)
	}
	if shot.OriginalWidth != 800 || shot.OriginalHeight != 600 || shot.OriginalBytes != len(pngBytes) {
		t.Fatalf("original metadata wrong: %+v", shot)
	}
	if shot.MIMEType != "image/jpeg" {
		t.Fatalf("mime = %q", shot.MIMEType)
	}
	if len(shot.JPEG) > maxScreenshotBytes {
		t.Fatalf("jpeg too large: %d", len(shot.JPEG))
	}
	img, err := jpeg.Decode(bytes.NewReader(shot.JPEG))
	if err != nil {
		t.Fatalf("result is not valid JPEG: %v", err)
	}
	if img.Bounds().Dx() != 400 || img.Bounds().Dy() != 300 {
		t.Fatalf("decoded size = %v", img.Bounds())
	}
}

func TestCompressScreenshotCapsSizeForNoisyImage(t *testing.T) {
	// High-entropy content is the worst case for JPEG. The loop must reduce
	// quality/size until the 1.5 MiB hard cap holds.
	pngBytes := makeTestPNG(t, 1200, 900, true)
	shot, err := compressScreenshotPNG(pngBytes, 1200, 95)
	if err != nil {
		t.Fatal(err)
	}
	if len(shot.JPEG) > maxScreenshotBytes {
		t.Fatalf("jpeg exceeds cap: %d > %d", len(shot.JPEG), maxScreenshotBytes)
	}
	if _, err := jpeg.Decode(bytes.NewReader(shot.JPEG)); err != nil {
		t.Fatalf("capped output is not valid JPEG: %v", err)
	}
}

func TestCompressScreenshotRejectsInvalidInput(t *testing.T) {
	if _, err := compressScreenshotPNG([]byte("not a png"), 800, 75); err == nil {
		t.Fatal("expected error for non-PNG input")
	}
	if _, err := compressScreenshotPNG(nil, 800, 75); err == nil {
		t.Fatal("expected error for empty input")
	}
}

func TestIsSafeCleanupPath(t *testing.T) {
	hint := "ulink-screen-123-abcd.png"
	for _, p := range []string{
		"/tmp/" + hint,
		"/Users/sen/Library/Caches/" + hint,
		`C:\Users\Master\AppData\Local\Temp\` + hint,
	} {
		if !isSafeCleanupPath(p, hint) {
			t.Errorf("safe path rejected: %q", p)
		}
	}
	for _, p := range []string{
		"",
		"/tmp/" + hint + "; rm -rf /",
		"$HOME/" + hint,
		"/tmp/" + hint + "'",
		"/tmp/other.png",
	} {
		if isSafeCleanupPath(p, hint) {
			t.Errorf("unsafe path accepted: %q", p)
		}
	}
}

func TestArgIntValidation(t *testing.T) {
	args := map[string]any{"timeout_sec": float64(30), "max_output_bytes": float64(4096)}
	if v, err := argInt(args, "timeout_sec", 120, 1, 86400); err != nil || v != 30 {
		t.Fatalf("timeout_sec = %d, %v", v, err)
	}
	if v, err := argInt(args, "missing", 7, 1, 10); err != nil || v != 7 {
		t.Fatalf("default = %d, %v", v, err)
	}
	if _, err := argInt(args, "timeout_sec", 120, 60, 86400); err == nil {
		t.Fatal("out-of-range value should error")
	}
	if _, err := argInt(map[string]any{"x": "abc"}, "x", 1, 1, 10); err == nil {
		t.Fatal("non-number should error")
	}
	if _, err := argInt(map[string]any{"x": 1.5}, "x", 1, 1, 10); err == nil {
		t.Fatal("non-integer should error")
	}
}
