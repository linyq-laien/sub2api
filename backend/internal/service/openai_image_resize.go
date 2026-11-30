package service

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"strings"

	"github.com/gin-gonic/gin"
	xdraw "golang.org/x/image/draw"
)

const (
	// Upstream (ChatGPT OAuth) may return a different size than requested.
	// Results are resized to the requested WxH unless source or target is
	// larger than this pixel budget; then the honest actual size is kept.
	maxOpenAIImageResizePixels = 4096 * 4096
	// Aspect ratios closer than 1% are treated as equal and scaled directly.
	openAIImageResizeAspectTolerance = 0.01
	defaultOpenAIImageResizeJPEGQ    = 90

	openAIImageResizeSpecContextKey = "openai_image_resize_spec"
)

// openAIImageResizeSpec is the explicit WxH a client requested plus the
// request fields that control padding and re-encoding.
type openAIImageResizeSpec struct {
	Width       int
	Height      int
	Transparent bool
	Compression *int
}

// newOpenAIImageResizeSpec returns nil unless the request size is an explicit
// WxH; "auto", empty and tier strings such as "1K" are never enforced.
func newOpenAIImageResizeSpec(parsed *OpenAIImagesRequest) *openAIImageResizeSpec {
	if parsed == nil {
		return nil
	}
	width, height, ok := parseImageBillingDimensions(parsed.Size)
	if !ok {
		return nil
	}
	return &openAIImageResizeSpec{
		Width:       width,
		Height:      height,
		Transparent: strings.EqualFold(strings.TrimSpace(parsed.Background), "transparent"),
		Compression: parsed.OutputCompression,
	}
}

func setOpenAIImageResizeSpec(c *gin.Context, parsed *OpenAIImagesRequest) {
	if c == nil {
		return
	}
	if spec := newOpenAIImageResizeSpec(parsed); spec != nil {
		c.Set(openAIImageResizeSpecContextKey, spec)
	}
}

func openAIImageResizeSpecFromContext(c *gin.Context) *openAIImageResizeSpec {
	if c == nil {
		return nil
	}
	value, _ := c.Get(openAIImageResizeSpecContextKey)
	spec, _ := value.(*openAIImageResizeSpec)
	return spec
}

// enforceOpenAIImageResultSize resizes a base64 image to spec and returns the
// image plus its actual "WxH". When resizing is not applicable or fails, the
// original image is returned with its honest detected size ("" if unknown).
func enforceOpenAIImageResultSize(encoded string, spec *openAIImageResizeSpec) (string, string) {
	size := detectOpenAIImageResultSize(encoded)
	if size == "" || spec == nil {
		return encoded, size
	}
	srcW, srcH, ok := parseImageBillingDimensions(size)
	if !ok || (srcW == spec.Width && srcH == spec.Height) {
		return encoded, size
	}
	if srcW*srcH > maxOpenAIImageResizePixels || spec.Width*spec.Height > maxOpenAIImageResizePixels {
		return encoded, size
	}
	// Fit scale is min(W/srcW, H/srcH); above 1 would enlarge the image,
	// fabricating detail and billing a tier upstream never produced.
	if spec.Width > srcW && spec.Height > srcH {
		return encoded, size
	}
	resized, ok := resizeOpenAIImageBase64(encoded, spec)
	if !ok {
		return encoded, size
	}
	return resized, fmt.Sprintf("%dx%d", spec.Width, spec.Height)
}

func resizeOpenAIImageBase64(encoded string, spec *openAIImageResizeSpec) (string, bool) {
	prefix := ""
	payload := strings.TrimSpace(encoded)
	if strings.HasPrefix(strings.ToLower(payload), "data:") {
		comma := strings.IndexByte(payload, ',')
		if comma < 0 {
			return "", false
		}
		prefix = payload[:comma+1]
		payload = strings.TrimSpace(payload[comma+1:])
	}
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(payload)
		if err != nil {
			return "", false
		}
	}
	src, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", false
	}
	var encodeAlpha bool
	switch format {
	case "png":
		encodeAlpha = true
	case "jpeg":
	default:
		// gif and any other decodable format cannot be re-encoded faithfully.
		return "", false
	}

	dst := scaleOpenAIImageToSpec(src, spec, encodeAlpha && spec.Transparent)

	var out bytes.Buffer
	if format == "png" {
		err = png.Encode(&out, dst)
	} else {
		quality := defaultOpenAIImageResizeJPEGQ
		if spec.Compression != nil && *spec.Compression >= 1 && *spec.Compression <= 100 {
			quality = *spec.Compression
		}
		err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality})
	}
	if err != nil {
		return "", false
	}
	return prefix + base64.StdEncoding.EncodeToString(out.Bytes()), true
}

// scaleOpenAIImageToSpec scales src to exactly spec's WxH when aspect ratios
// match, otherwise scales it to fit inside and centers it on a padded canvas.
func scaleOpenAIImageToSpec(src image.Image, spec *openAIImageResizeSpec, transparentPad bool) *image.NRGBA {
	bounds := src.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, spec.Width, spec.Height))

	left, right := int64(srcW)*int64(spec.Height), int64(srcH)*int64(spec.Width)
	target := image.Rect(0, 0, spec.Width, spec.Height)
	if math.Abs(float64(left-right)) > openAIImageResizeAspectTolerance*math.Max(float64(left), float64(right)) {
		scale := min(float64(spec.Width)/float64(srcW), float64(spec.Height)/float64(srcH))
		w := min(max(int(math.Round(float64(srcW)*scale)), 1), spec.Width)
		h := min(max(int(math.Round(float64(srcH)*scale)), 1), spec.Height)
		x, y := (spec.Width-w)/2, (spec.Height-h)/2
		target = image.Rect(x, y, x+w, y+h)
	}

	op := xdraw.Src
	if !transparentPad {
		draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
		op = xdraw.Over
	}
	xdraw.CatmullRom.Scale(dst, target, src, bounds, op, nil)
	return dst
}

// resizeOpenAIResponsesImageResults enforces the requested size on every
// result and records the final actual size on it.
func resizeOpenAIResponsesImageResults(results []openAIResponsesImageResult, spec *openAIImageResizeSpec) {
	if spec == nil {
		return
	}
	for i := range results {
		encoded, size := enforceOpenAIImageResultSize(results[i].Result, spec)
		results[i].Result = encoded
		if size != "" {
			results[i].Size = size
		}
	}
}
