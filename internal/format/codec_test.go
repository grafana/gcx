package format_test

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/format"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestYAMLCodec_ExponentFloatsRoundTripAsNumbers(t *testing.T) {
	in := map[string]any{
		"small":    1e-07,
		"large":    1e21,
		"negative": -2.5e-10,
		"plain":    3.0,
		"text":     "1e-07",
	}

	var buf bytes.Buffer
	require.NoError(t, format.NewYAMLCodec().Encode(&buf, in))

	var out map[string]any
	require.NoError(t, newPromotingCodec().Decode(&buf, &out))

	assert.InDelta(t, 1e-07, out["small"], 0)
	assert.InDelta(t, 1e21, out["large"], 0)
	assert.InDelta(t, -2.5e-10, out["negative"], 0)
	assert.EqualValues(t, 3, out["plain"])
	assert.Equal(t, "1e-07", out["text"], "a quoted string must stay a string")
}

func TestYAMLCodec_DecodeExponentFloatEdgeCases(t *testing.T) {
	var out map[string]any
	src := "1e3: key\nquoted: '1e-07'\nsingle: 1E+2\nlist:\n  - 1e-07\n  - e5\n"
	require.NoError(t, newPromotingCodec().Decode(strings.NewReader(src), &out))

	assert.Equal(t, "key", out["1e3"], "mapping keys stay strings")
	assert.Equal(t, "1e-07", out["quoted"])
	assert.InDelta(t, 100.0, out["single"], 0)
	assert.Equal(t, []any{1e-07, "e5"}, out["list"])
}

func TestYAMLCodec_DecodeEmptyInputIsEOF(t *testing.T) {
	var out map[string]any
	err := newPromotingCodec().Decode(strings.NewReader(""), &out)
	assert.ErrorIs(t, err, io.EOF)
}

func newPromotingCodec() *format.YAMLCodec {
	c := format.NewYAMLCodec()
	c.PromoteExponentFloats = true

	return c
}

func TestYAMLCodec_DefaultKeepsExponentStrings(t *testing.T) {
	var out map[string]any
	require.NoError(t, format.NewYAMLCodec().Decode(strings.NewReader("sha: 4385e12\nbig: 1e10\n"), &out))

	assert.Equal(t, "4385e12", out["sha"])
	assert.Equal(t, "1e10", out["big"])
}

func TestYAMLCodec_BlockScalarsStayStrings(t *testing.T) {
	for _, indicator := range []string{"|", "|-", ">", ">-"} {
		var out map[string]any
		src := "a: " + indicator + "\n  1e5\nb: 1e5\n"
		require.NoError(t, newPromotingCodec().Decode(strings.NewReader(src), &out), indicator)

		assert.IsType(t, "", out["a"], indicator)
		assert.InDelta(t, 1e5, out["b"], 0, indicator)
	}
}

func TestYAMLCodec_ExplicitStringTagAndOutOfRange(t *testing.T) {
	var out map[string]any
	src := "a: !!str 1e5\nb: 1e400\nc: 1e5\n"
	require.NoError(t, newPromotingCodec().Decode(strings.NewReader(src), &out))

	assert.Equal(t, "1e5", out["a"])
	assert.Equal(t, "1e400", out["b"])
	assert.InDelta(t, 1e5, out["c"], 0)
}

func TestYAMLCodec_EmptyFirstDocumentIsEOF(t *testing.T) {
	for _, codec := range []*format.YAMLCodec{format.NewYAMLCodec(), newPromotingCodec()} {
		var out map[string]any
		err := codec.Decode(strings.NewReader("---\n---\na: 1e5\n"), &out)
		assert.ErrorIs(t, err, io.EOF, "promote=%v", codec.PromoteExponentFloats)
	}
}

func TestYAMLCodec_UnmarshalerTargetGetsPromotedFloat(t *testing.T) {
	var out unstructuredLike
	require.NoError(t, newPromotingCodec().Decode(strings.NewReader("spec:\n  v: 1e-07\n"), &out))
	assert.InDelta(t, 1e-07, out.Spec["v"], 0)
}

// unstructuredLike implements json.Unmarshaler like unstructured.Unstructured.
type unstructuredLike struct {
	Spec map[string]any `json:"spec"`
}

func (u *unstructuredLike) UnmarshalJSON(b []byte) error {
	var raw struct {
		Spec map[string]any `json:"spec"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	u.Spec = raw.Spec

	return nil
}

func TestYAMLCodec_UnmarshalerTargetWithComment(t *testing.T) {
	var out unstructuredLike
	require.NoError(t, newPromotingCodec().Decode(strings.NewReader("spec:\n  # was 1e-07\n  v: 1e-07\n"), &out))
	assert.InDelta(t, 1e-07, out.Spec["v"], 0)
}

func TestYAMLCodec_BytesAsBase64_DecodeTrimsPadding(t *testing.T) {
	type doc struct {
		Data []byte `json:"data"`
	}

	for _, input := range []string{"a", "hi", "abc", "abcd", "-----BEGIN CERTIFICATE-----\n"} {
		t.Run(input, func(t *testing.T) {
			codec := &format.YAMLCodec{BytesAsBase64: true}

			var encoded bytes.Buffer
			require.NoError(t, codec.Encode(&encoded, doc{Data: []byte(input)}))

			var got doc
			require.NoError(t, codec.Decode(strings.NewReader(encoded.String()), &got))
			require.Equal(t, input, string(got.Data))
		})
	}
}
