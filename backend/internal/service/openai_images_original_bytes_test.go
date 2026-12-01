package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func codexDirectOriginalBytesTestRun(t *testing.T, path string, stream bool, body string, upstreamBody string) (*OpenAIForwardResult, string) {
	t.Helper()
	c, rec := newOpenAIImagesTestContext(t, []byte(body))
	if path != "" {
		c.Request.URL.Path = path
	}
	contentType := "application/json"
	if stream {
		contentType = "text/event-stream"
	}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := newOpenAIImagesTestService(upstream)
	parsed, err := svc.ParseOpenAIImagesRequest(c, []byte(body))
	require.NoError(t, err)
	result, err := svc.ForwardImages(context.Background(), c, directImagesTestAccount(), []byte(body), parsed, "")
	require.NoError(t, err)
	return result, rec.Body.String()
}

// The native ChatGPT-backed path forwards upstream image bytes untouched, even
// when the upstream size differs from the explicit WxH the client requested,
// and reports the detected size for billing.
func TestCodexDirectImagesKeepOriginalBytes(t *testing.T) {
	wide := encodeOpenAIImageTestPNG(t, 1536, 1024)
	square := encodeOpenAIImageTestPNG(t, 1254, 1254)
	large := encodeOpenAIImageTestPNG(t, 2048, 2048)

	t.Run("non-stream n=2 url", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"draw","size":"1024x1024","n":2,"response_format":"url"}`
		upstream := fmt.Sprintf(`{"data":[{"b64_json":%q},{"b64_json":%q}],"usage":{"input_tokens":1,"output_tokens":2}}`, wide, square)
		result, out := codexDirectOriginalBytesTestRun(t, "", false, body, upstream)

		require.Equal(t, []string{"1536x1024", "1254x1254"}, result.ImageOutputSizes)
		require.Equal(t, "1536x1024", gjson.Get(out, "size").String())
		for i, want := range []struct{ encoded, size string }{{wide, "1536x1024"}, {square, "1254x1254"}} {
			require.Equal(t, want.size, gjson.Get(out, fmt.Sprintf("data.%d.size", i)).String())
			require.Equal(t, "data:image/png;base64,"+want.encoded, gjson.Get(out, fmt.Sprintf("data.%d.url", i)).String())
		}
	})

	t.Run("non-stream b64_json larger than requested", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"draw","size":"1024x1024"}`
		upstream := fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, large)
		result, out := codexDirectOriginalBytesTestRun(t, "", false, body, upstream)

		require.Equal(t, []string{"2048x2048"}, result.ImageOutputSizes)
		require.Equal(t, "2048x2048", gjson.Get(out, "data.0.size").String())
		require.Equal(t, large, gjson.Get(out, "data.0.b64_json").String())

		ApplyOpenAIImageBillingResolution(result)
		require.Equal(t, "2048x2048", result.ImageOutputSize)
		require.Equal(t, ImageSizeSourceInput, result.ImageSizeSource)
	})

	t.Run("non-stream edits", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"edit","size":"1024x1024","images":[{"image_url":"data:image/png;base64,AA=="}]}`
		upstream := fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, square)
		result, out := codexDirectOriginalBytesTestRun(t, "/v1/images/edits", false, body, upstream)

		require.Equal(t, []string{"1254x1254"}, result.ImageOutputSizes)
		require.Equal(t, "1254x1254", gjson.Get(out, "data.0.size").String())
		require.Equal(t, square, gjson.Get(out, "data.0.b64_json").String())
	})

	t.Run("stream", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"draw","size":"1024x1024","stream":true}`
		upstream := fmt.Sprintf("data: {\"type\":\"image_generation.completed\",\"b64_json\":%q,\"usage\":{\"input_tokens\":1,\"output_tokens\":2}}\n\n", wide)
		result, out := codexDirectOriginalBytesTestRun(t, "", true, body, upstream)

		require.Equal(t, []string{"1536x1024"}, result.ImageOutputSizes)
		events := parseOpenAIImageTestSSEEvents(out)
		completed, ok := findOpenAIImageTestSSEEvent(events, "image_generation.completed")
		require.True(t, ok)
		require.Equal(t, "1536x1024", gjson.Get(completed.Data, "size").String())
		require.Equal(t, wide, gjson.Get(completed.Data, "b64_json").String())
	})

	t.Run("stream larger than requested", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"draw","size":"1024x1024","stream":true}`
		upstream := fmt.Sprintf("data: {\"type\":\"image_generation.completed\",\"b64_json\":%q}\n\n", large)
		result, out := codexDirectOriginalBytesTestRun(t, "", true, body, upstream)

		require.Equal(t, []string{"2048x2048"}, result.ImageOutputSizes)
		events := parseOpenAIImageTestSSEEvents(out)
		completed, ok := findOpenAIImageTestSSEEvent(events, "image_generation.completed")
		require.True(t, ok)
		require.Equal(t, large, gjson.Get(completed.Data, "b64_json").String())
	})

	t.Run("auto size untouched", func(t *testing.T) {
		body := `{"model":"gpt-image-2","prompt":"draw","size":"auto"}`
		upstream := fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, wide)
		result, out := codexDirectOriginalBytesTestRun(t, "", false, body, upstream)

		require.Equal(t, []string{"1536x1024"}, result.ImageOutputSizes)
		require.Equal(t, "1536x1024", gjson.Get(out, "data.0.size").String())
		require.Equal(t, wide, gjson.Get(out, "data.0.b64_json").String())
	})
}
