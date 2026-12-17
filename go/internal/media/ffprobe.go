package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// probeResult is ffprobe's JSON for a file: what MediaOptimizationService's
// probe() returns (every stream and the container), and the stream groups
// the FFmpeg image engine reads.
type probeResult struct {
	Streams      []probeStream `json:"streams"`
	StreamGroups []probeGroup  `json:"stream_groups"`
	Format       struct {
		Duration phpValue `json:"duration"`
	} `json:"format"`
}

// probeStream is the part of one ffprobe stream the converter reads.
type probeStream struct {
	CodecType         string         `json:"codec_type"`
	CodecName         string         `json:"codec_name"`
	Width             phpValue       `json:"width"`
	Height            phpValue       `json:"height"`
	PixFmt            string         `json:"pix_fmt"`
	Profile           string         `json:"profile"`
	Channels          phpValue       `json:"channels"`
	Duration          phpValue       `json:"duration"`
	ColorTransfer     phpValue       `json:"color_transfer"`
	SampleAspectRatio phpValue       `json:"sample_aspect_ratio"`
	Disposition       map[string]any `json:"disposition"`
	SideData          []struct {
		Type     phpValue `json:"side_data_type"`
		Rotation phpValue `json:"rotation"`
	} `json:"side_data_list"`
}

// probeGroup is one ffprobe stream group (a HEIF tile grid).
type probeGroup struct {
	Type        string         `json:"type"`
	Disposition map[string]any `json:"disposition"`
	Components  []struct {
		Width  int64 `json:"width"`
		Height int64 `json:"height"`
	} `json:"components"`
}

// phpValue is a JSON value read the way the PHP converter reads
// json_decode's result: set reports that the key is there and not null
// (isset), and the casts follow PHP's (int), (float) and (string) for what
// ffprobe prints: integers, decimal strings and booleans. Values ffprobe
// never prints do not follow PHP: an array or object reads as 0 and ""
// (PHP: 1 when not empty, and "Array"), a float's string keeps Go's form
// (PHP's (string)1e300 is "1.0E+300"), and an integer out of range is 0
// (PHP wraps a float and saturates a string).
type phpValue struct {
	set bool
	raw json.RawMessage
}

func (v *phpValue) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*v = phpValue{}
		return nil
	}
	*v = phpValue{set: true, raw: bytes.Clone(b)}
	return nil
}

// float is PHP's (float) cast: a number as it is, a string by its leading
// numeric part, true 1, anything else 0.
func (v phpValue) float() float64 {
	if !v.set {
		return 0
	}
	var s string
	if json.Unmarshal(v.raw, &s) == nil {
		return leadingFloat(s)
	}
	var f float64
	if json.Unmarshal(v.raw, &f) == nil {
		return f
	}
	if string(v.raw) == "true" {
		return 1
	}
	return 0
}

// int is PHP's (int) cast: a float truncated toward zero, a numeric string
// by its leading numeric part.
func (v phpValue) int() int64 {
	if !v.set {
		return 0
	}
	var s string
	if json.Unmarshal(v.raw, &s) == nil {
		return phpIntOfFloat(leadingFloat(s), s)
	}
	var n int64
	if json.Unmarshal(v.raw, &n) == nil {
		return n
	}
	return phpIntOfFloat(v.float(), "")
}

// string is PHP's (string) cast of a string, an integer or a boolean; an
// array or object is "" (see phpValue).
func (v phpValue) string() string {
	if !v.set {
		return ""
	}
	var s string
	if json.Unmarshal(v.raw, &s) == nil {
		return s
	}
	switch string(v.raw) {
	case "true":
		return "1"
	case "false":
		return ""
	}
	if len(v.raw) > 0 && (v.raw[0] == '[' || v.raw[0] == '{') {
		return ""
	}
	return string(v.raw)
}

// isString reports a JSON string equal to s (PHP's strict in_array).
func (v phpValue) isString(s string) bool {
	var got string
	return v.set && json.Unmarshal(v.raw, &got) == nil && got == s
}

var leadingNumber = regexp.MustCompile(`^[ \t\n\r\v\f]*[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?`)

// leadingFloat is PHP 8's numeric-prefix conversion of a string.
func leadingFloat(s string) float64 {
	m := leadingNumber.FindString(s)
	if m == "" {
		return 0
	}
	f, err := strconv.ParseFloat(strings.TrimLeft(m, " \t\n\r\v\f"), 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0
	}
	return f
}

// phpIntOfFloat truncates toward zero as PHP 8's (int) does. An integer
// string keeps its exact value. A value out of range (or NaN) gives 0,
// which is not PHP's (see phpValue); ffprobe never prints one.
func phpIntOfFloat(f float64, s string) int64 {
	if s != "" {
		if n, err := strconv.ParseInt(strings.TrimLeft(s, " \t\n\r\v\f"), 10, 64); err == nil {
			return n
		}
	}
	if math.IsNaN(f) || f >= 9.223372036854775807e18 || f < -9.223372036854775808e18 {
		return 0
	}
	return int64(f)
}

// disposition reads one flag of a disposition map as (int).
func disposition(d map[string]any, key string) int64 {
	switch v := d[key].(type) {
	case float64:
		return int64(v)
	case string:
		return phpIntOfFloat(leadingFloat(v), v)
	case bool:
		if v {
			return 1
		}
	}
	return 0
}

// maxProbeOutput caps ffprobe's JSON: a file with thousands of streams is
// refused rather than parsed.
const maxProbeOutput = 1 << 20

// probe runs ffprobe on a data-root-relative file with the demuxer pinned
// and the file: protocol only, as the PHP converter's probe(), in the work
// folder work. groups adds -show_stream_groups, which the FFmpeg image
// engine needs.
func (c *Converter) probe(ctx context.Context, work, rel, demuxer string, groups bool) (probeResult, error) {
	args := []string{"-v", "error", "-protocol_whitelist", "file", "-f", demuxer, "-show_streams", "-show_format"}
	if groups {
		args = append(args, "-show_stream_groups")
	}
	args = append(args, "-of", "json", "file:"+c.abs(rel))
	res, err := c.run(ctx, runSpec{
		name: "ffprobe", path: c.FFprobe, args: args, dir: work,
		timeout: probeTimeout, maxStdout: maxProbeOutput,
	})
	if err != nil {
		return probeResult{}, err
	}
	if res.Truncated {
		return probeResult{}, fmt.Errorf("ffprobe printed more than %d bytes", maxProbeOutput)
	}
	var p probeResult
	if err := json.Unmarshal(res.Stdout, &p); err != nil {
		return probeResult{}, fmt.Errorf("ffprobe printed no JSON: %w", err)
	}
	return p, nil
}
