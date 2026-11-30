package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func resizeTestSolidPNG(t *testing.T, width, height int, c color.NRGBA) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func resizeTestDecode(t *testing.T, encoded string) (image.Image, string) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	img, format, err := image.Decode(bytes.NewReader(raw))
	require.NoError(t, err)
	return img, format
}

func resizeTestSpec(t *testing.T, size, background string, compression *int) *openAIImageResizeSpec {
	t.Helper()
	spec := newOpenAIImageResizeSpec(&OpenAIImagesRequest{Size: size, Background: background, OutputCompression: compression})
	require.NotNil(t, spec)
	return spec
}

func TestEnforceOpenAIImageResultSizeScalesSameAspect(t *testing.T) {
	src := resizeTestSolidPNG(t, 1254, 1254, color.NRGBA{R: 200, G: 10, B: 10, A: 255})

	out, size := enforceOpenAIImageResultSize(src, resizeTestSpec(t, "1024x1024", "", nil))

	require.Equal(t, "1024x1024", size)
	img, format := resizeTestDecode(t, out)
	require.Equal(t, "png", format)
	require.Equal(t, image.Rect(0, 0, 1024, 1024), img.Bounds())
	r, _, _, a := img.At(0, 0).RGBA()
	require.Equal(t, uint32(0xffff), a)
	require.InDelta(t, 200, int(r>>8), 2)
}

func TestEnforceOpenAIImageResultSizePadsDifferentAspectWithWhite(t *testing.T) {
	src := resizeTestSolidPNG(t, 1536, 1024, color.NRGBA{R: 255, A: 255})

	out, size := enforceOpenAIImageResultSize(src, resizeTestSpec(t, "1024x1024", "auto", nil))

	require.Equal(t, "1024x1024", size)
	img, _ := resizeTestDecode(t, out)
	require.Equal(t, image.Rect(0, 0, 1024, 1024), img.Bounds())
	// 1536x1024 fits as 1024x683 centered: rows 170..852 hold content.
	for _, y := range []int{0, 100, 169, 853, 1023} {
		require.Equal(t, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, color.NRGBAModel.Convert(img.At(512, y)), "row %d", y)
	}
	require.Equal(t, color.NRGBA{R: 255, A: 255}, color.NRGBAModel.Convert(img.At(512, 512)))
	require.Equal(t, color.NRGBA{R: 255, A: 255}, color.NRGBAModel.Convert(img.At(0, 512)))
}

func TestEnforceOpenAIImageResultSizeTransparentPadding(t *testing.T) {
	src := resizeTestSolidPNG(t, 1536, 1024, color.NRGBA{B: 255, A: 255})

	out, size := enforceOpenAIImageResultSize(src, resizeTestSpec(t, "1024x1024", "transparent", nil))

	require.Equal(t, "1024x1024", size)
	img, _ := resizeTestDecode(t, out)
	for _, y := range []int{0, 100, 169, 853, 1023} {
		_, _, _, a := img.At(512, y).RGBA()
		require.Zero(t, a, "row %d", y)
	}
	_, _, _, a := img.At(512, 512).RGBA()
	require.Equal(t, uint32(0xffff), a)
}

func TestEnforceOpenAIImageResultSizeKeepsJPEG(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for y := range 360 {
		for x := range 640 {
			img.SetNRGBA(x, y, color.NRGBA{G: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	src := base64.StdEncoding.EncodeToString(buf.Bytes())

	quality := 40
	out, size := enforceOpenAIImageResultSize(src, resizeTestSpec(t, "512x512", "transparent", &quality))

	require.Equal(t, "512x512", size)
	decoded, format := resizeTestDecode(t, out)
	require.Equal(t, "jpeg", format)
	require.Equal(t, image.Rect(0, 0, 512, 512), decoded.Bounds())
	// JPEG cannot carry alpha: padding is white even for transparent requests.
	r, g, b, _ := decoded.At(256, 0).RGBA()
	require.InDelta(t, 255, int(r>>8), 3)
	require.InDelta(t, 255, int(g>>8), 3)
	require.InDelta(t, 255, int(b>>8), 3)
}

func TestEnforceOpenAIImageResultSizeLeavesUnsupportedInputsUnchanged(t *testing.T) {
	webp := encodeOpenAIImageTestWebPVP8X(1536, 1024)
	out, size := enforceOpenAIImageResultSize(webp, resizeTestSpec(t, "1024x1024", "", nil))
	require.Equal(t, webp, out)
	require.Equal(t, "1536x1024", size)

	pngSrc := resizeTestSolidPNG(t, 64, 32, color.NRGBA{A: 255})
	for _, req := range []*OpenAIImagesRequest{
		{Size: "auto"}, {Size: ""}, {Size: "1K"}, {Size: "2k"}, {Size: "bad"}, nil,
	} {
		out, size = enforceOpenAIImageResultSize(pngSrc, newOpenAIImageResizeSpec(req))
		require.Equal(t, pngSrc, out)
		require.Equal(t, "64x32", size)
	}

	out, size = enforceOpenAIImageResultSize(pngSrc, resizeTestSpec(t, "64x32", "", nil))
	require.Equal(t, pngSrc, out)
	require.Equal(t, "64x32", size)

	out, size = enforceOpenAIImageResultSize("not-image", resizeTestSpec(t, "64x32", "", nil))
	require.Equal(t, "not-image", out)
	require.Empty(t, size)
}

func TestEnforceOpenAIImageResultSizeRespectsPixelCap(t *testing.T) {
	src := resizeTestSolidPNG(t, 64, 64, color.NRGBA{A: 255})
	out, size := enforceOpenAIImageResultSize(src, resizeTestSpec(t, "8192x8192", "", nil))
	require.Equal(t, src, out)
	require.Equal(t, "64x64", size)
}

func codexDirectResizeTestRun(t *testing.T, stream bool, body string, upstreamBody string) (*OpenAIForwardResult, string) {
	t.Helper()
	c, rec := newOpenAIImagesTestContext(t, []byte(body))
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {map[bool]string{true: "text/event-stream", false: "application/json"}[stream]}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := newOpenAIImagesTestService(upstream)
	parsed, err := svc.ParseOpenAIImagesRequest(c, []byte(body))
	require.NoError(t, err)
	result, err := svc.ForwardImages(context.Background(), c, directImagesTestAccount(), []byte(body), parsed, "")
	require.NoError(t, err)
	return result, rec.Body.String()
}

func TestCodexDirectImagesResizeToRequestedSize(t *testing.T) {
	wide := resizeTestSolidPNG(t, 1536, 1024, color.NRGBA{R: 255, A: 255})
	square := resizeTestSolidPNG(t, 1254, 1254, color.NRGBA{G: 255, A: 255})

	t.Run("non-stream n=2 url", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"draw","size":"1024x1024","n":2,"response_format":"url"}`
		upstream := fmt.Sprintf(`{"data":[{"b64_json":%q},{"b64_json":%q}],"usage":{"input_tokens":1,"output_tokens":2}}`, wide, square)
		result, out := codexDirectResizeTestRun(t, false, body, upstream)

		require.Equal(t, []string{"1024x1024", "1024x1024"}, result.ImageOutputSizes)
		require.Equal(t, "1024x1024", gjson.Get(out, "size").String())
		for i := range 2 {
			require.Equal(t, "1024x1024", gjson.Get(out, fmt.Sprintf("data.%d.size", i)).String())
			url := gjson.Get(out, fmt.Sprintf("data.%d.url", i)).String()
			require.True(t, strings.HasPrefix(url, "data:image/png;base64,"))
			require.Equal(t, "1024x1024", detectOpenAIImageResultSize(strings.TrimPrefix(url, "data:image/png;base64,")))
		}
	})

	t.Run("non-stream edits", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"edit","size":"1024x1024","images":[{"image_url":"data:image/png;base64,AA=="}]}`
		c, rec := newOpenAIImagesTestContext(t, []byte(body))
		c.Request.URL.Path = "/v1/images/edits"
		upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, square)))}}
		svc := newOpenAIImagesTestService(upstream)
		parsed, err := svc.ParseOpenAIImagesRequest(c, []byte(body))
		require.NoError(t, err)
		result, err := svc.ForwardImages(context.Background(), c, directImagesTestAccount(), []byte(body), parsed, "")
		require.NoError(t, err)
		require.Equal(t, []string{"1024x1024"}, result.ImageOutputSizes)
		require.Equal(t, "1024x1024", gjson.Get(rec.Body.String(), "data.0.size").String())
		require.Equal(t, "1024x1024", detectOpenAIImageResultSize(gjson.Get(rec.Body.String(), "data.0.b64_json").String()))
	})

	t.Run("stream", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"draw","size":"1024x1024","stream":true}`
		upstream := fmt.Sprintf("data: {\"type\":\"image_generation.completed\",\"b64_json\":%q,\"usage\":{\"input_tokens\":1,\"output_tokens\":2}}\n\n", wide)
		result, out := codexDirectResizeTestRun(t, true, body, upstream)

		require.Equal(t, []string{"1024x1024"}, result.ImageOutputSizes)
		events := parseOpenAIImageTestSSEEvents(out)
		completed, ok := findOpenAIImageTestSSEEvent(events, "image_generation.completed")
		require.True(t, ok)
		require.Equal(t, "1024x1024", gjson.Get(completed.Data, "size").String())
		require.Equal(t, "1024x1024", detectOpenAIImageResultSize(gjson.Get(completed.Data, "b64_json").String()))
	})

	t.Run("auto size untouched", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"draw","size":"auto"}`
		upstream := fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, wide)
		result, out := codexDirectResizeTestRun(t, false, body, upstream)

		require.Equal(t, []string{"1536x1024"}, result.ImageOutputSizes)
		require.Equal(t, "1536x1024", gjson.Get(out, "data.0.size").String())
		require.Equal(t, wide, gjson.Get(out, "data.0.b64_json").String())
	})
}
