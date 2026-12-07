package main

import (
	"image"
	"image/color"
	"testing"
)

// gradientImg is a size*size picture with a diagonal gradient and a dark square, so its hash is
// not flat.
func gradientImg(size int, tint uint8) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			v := uint8((x + y) * 255 / (2 * size))
			if x > size/4 && x < size/2 && y > size/2 && y < 3*size/4 {
				v = 10
			}
			img.Set(x, y, color.RGBA{R: v, G: v, B: min(255, v+tint), A: 255})
		}
	}
	return img
}

func TestCompareIconsSamePictureOtherSize(t *testing.T) {
	a := iconSigOf(gradientImg(170, 0))
	b := iconSigOf(gradientImg(64, 0))
	dist, col := compareIcons(a, b)
	if dist > 6 || col > iconColorTolerance {
		t.Errorf("same picture at another size: distance %d, color %.1f", dist, col)
	}
}

func TestCompareIconsDifferentPicture(t *testing.T) {
	a := iconSigOf(gradientImg(100, 0))
	// mirrored picture: the gradient runs the other way
	m := image.NewRGBA(image.Rect(0, 0, 100, 100))
	src := gradientImg(100, 0)
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			m.Set(99-x, y, src.At(x, y))
		}
	}
	dist, _ := compareIcons(a, iconSigOf(m))
	if dist <= 10 {
		t.Errorf("mirrored picture should differ, distance %d", dist)
	}
}

func TestCompareIconsColor(t *testing.T) {
	red := image.NewRGBA(image.Rect(0, 0, 20, 20))
	blue := image.NewRGBA(image.Rect(0, 0, 20, 20))
	for i := 0; i < len(red.Pix); i += 4 {
		copy(red.Pix[i:], []uint8{200, 0, 0, 255})
		copy(blue.Pix[i:], []uint8{0, 0, 200, 255})
	}
	dist, col := compareIcons(iconSigOf(red), iconSigOf(blue))
	if dist != 0 || col < iconColorTolerance {
		t.Errorf("flat red vs flat blue: distance %d, color %.1f (the color must tell them apart)", dist, col)
	}
}

func TestBoxResizeTransparentIsWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4)) // fully transparent
	for _, p := range boxResize(img, 2, 2) {
		if p != [3]float64{255, 255, 255} {
			t.Fatalf("transparent pixel = %v, want white", p)
		}
	}
}
