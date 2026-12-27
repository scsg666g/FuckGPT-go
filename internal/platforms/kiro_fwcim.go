package platforms

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"math"
	"math/big"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

var kiroXXTEAKey = [4]uint32{1888420705, 2576816180, 2347232058, 874813317}

const kiroXXTEADelta uint32 = 0x9E3779B9

func xxteaEncrypt(dataStr string, key [4]uint32) []byte {
	raw := []byte(dataStr)
	for len(raw)%4 != 0 {
		raw = append(raw, 0)
	}
	n := len(raw) / 4
	if n < 2 {
		raw = append(raw, 0, 0, 0, 0)
		n = 2
	}
	v := make([]uint32, n)
	for i := range n {
		v[i] = binary.LittleEndian.Uint32(raw[i*4 : i*4+4])
	}
	rounds := 6 + 52/n
	s := v[n-1]
	var c uint32
	for range rounds {
		c += kiroXXTEADelta
		u := (c >> 2) & 3
		for d := range n {
			nx := v[(d+1)%n]
			mx := ((s >> 5) ^ (nx << 2)) + ((nx >> 3) ^ (s << 4))
			mx ^= (c ^ nx) + (key[(3&d)^int(u)] ^ s)
			v[d] += mx
			s = v[d]
		}
	}
	out := make([]byte, n*4)
	for i := range n {
		binary.LittleEndian.PutUint32(out[i*4:i*4+4], v[i])
	}
	return out
}

func kiroGenPerf(navStart int64) map[string]any {
	dns := navStart + int64(randIntRange(30, 40))
	conn := dns
	ssl := dns
	connEnd := dns + int64(randIntRange(1, 3))
	req := connEnd + int64(randIntRange(0, 2))
	respS := req + int64(randIntRange(250, 350))
	respE := respS
	domLoad := respE + int64(randIntRange(2, 5))
	domInt := domLoad + int64(randIntRange(2800, 3500))
	domClS := domInt
	domClE := domInt
	domComp := domClE + int64(randIntRange(800, 1200))
	loadS := domComp
	loadE := domComp
	return map[string]any{
		"connectStart": conn, "secureConnectionStart": ssl,
		"unloadEventEnd": 0, "domainLookupStart": dns,
		"domainLookupEnd": dns, "responseStart": respS,
		"connectEnd": connEnd, "responseEnd": respE,
		"requestStart": req, "domLoading": domLoad,
		"redirectStart": 0, "loadEventEnd": loadE,
		"domComplete": domComp, "navigationStart": navStart,
		"loadEventStart":             loadS,
		"domContentLoadedEventEnd":   domClE,
		"unloadEventStart":           0,
		"redirectEnd":                0,
		"domInteractive":             domInt,
		"fetchStart":                 dns,
		"domContentLoadedEventStart": domClS,
	}
}

var kiroRealHist = []int{
	13847, 42, 42, 40, 62, 33, 47, 29, 41, 37, 32, 25, 27, 53, 23, 22, 31, 20, 24,
	30, 34, 20, 37, 15, 21, 32, 25, 26, 66, 25, 16, 27, 26, 19, 22, 32, 38, 15, 39, 35, 49, 9, 29,
	43, 16, 26, 23, 15, 29, 30, 36, 46, 18, 29, 11, 30, 24, 27, 20, 27, 22, 19, 20, 38, 171, 32,
	25, 33, 15, 15, 6, 22, 11, 39, 31, 24, 18, 12, 17, 34, 17, 30, 17, 27, 25, 28, 20, 19, 19, 19,
	24, 34, 10, 24, 14, 27, 28, 18, 31, 27, 78, 28, 512, 41, 28, 22, 34, 15, 26, 29, 34, 16, 17,
	21, 17, 43, 17, 9, 24, 34, 17, 14, 26, 6, 20, 39, 28, 25, 230, 20, 44, 19, 8, 24, 18, 12, 28,
	16, 5, 28, 37, 21, 11, 27, 22, 30, 18, 16, 25, 18, 11, 25, 30, 104, 13, 38, 22, 22, 42, 18, 23,
	22, 32, 9, 30, 18, 5, 31, 34, 18, 24, 17, 22, 25, 12, 16, 34, 18, 28, 23, 15, 55, 45, 18, 21,
	31, 21, 28, 22, 21, 31, 30, 145, 29, 19, 34, 18, 21, 24, 37, 30, 19, 49, 34, 62, 62, 23, 24,
	21, 40, 27, 30, 37, 22, 38, 51, 40, 37, 29, 27, 53, 28, 31, 27, 37, 36, 40, 57, 31, 22, 41, 32,
	23, 35, 28, 58, 41, 45, 27, 38, 36, 48, 49, 30, 37, 78, 56, 36, 40, 62, 48, 81, 70, 59, 94, 13740,
}

var kiroGPUExt = []string{
	"ANGLE_instanced_arrays", "EXT_blend_minmax", "EXT_clip_control",
	"EXT_color_buffer_half_float", "EXT_depth_clamp",
	"EXT_disjoint_timer_query", "EXT_float_blend", "EXT_frag_depth",
	"EXT_polygon_offset_clamp", "EXT_shader_texture_lod",
	"EXT_texture_compression_bptc", "EXT_texture_compression_rgtc",
	"EXT_texture_filter_anisotropic", "EXT_texture_mirror_clamp_to_edge",
	"EXT_sRGB", "KHR_parallel_shader_compile", "OES_element_index_uint",
	"OES_fbo_render_mipmap", "OES_standard_derivatives", "OES_texture_float",
	"OES_texture_float_linear", "OES_texture_half_float",
	"OES_texture_half_float_linear", "OES_vertex_array_object",
	"WEBGL_blend_func_extended", "WEBGL_color_buffer_float",
	"WEBGL_compressed_texture_astc", "WEBGL_compressed_texture_etc",
	"WEBGL_compressed_texture_etc1", "WEBGL_compressed_texture_pvrtc",
	"WEBGL_compressed_texture_s3tc", "WEBGL_compressed_texture_s3tc_srgb",
	"WEBGL_debug_renderer_info", "WEBGL_debug_shaders",
	"WEBGL_depth_texture", "WEBGL_draw_buffers", "WEBGL_lose_context",
	"WEBGL_multi_draw", "WEBGL_polygon_mode",
}

func kiroHistAny() []any {
	out := make([]any, len(kiroRealHist))
	for i, v := range kiroRealHist {
		out[i] = v
	}
	return out
}

func kiroGPUExtAny() []any {
	out := make([]any, len(kiroGPUExt))
	for i, v := range kiroGPUExt {
		out[i] = v
	}
	return out
}

// kiroGenFwcim mirrors core.py gen_fwcim.
func kiroGenFwcim(locationURL, ubidMain string, canvasHash int64) string {
	nowMs := time.Now().UnixMilli()
	navStart := nowMs - int64(randIntRange(3500, 5000))
	if canvasHash == 0 {
		canvasHash = int64(randIntRange(1000000000, 2147483647))
	}
	plugins := "PDF Viewer Chrome PDF Viewer Chromium PDF Viewer Microsoft Edge PDF Viewer WebKit built-in PDF ||1440-900-900-30-*-*-*"
	historyLen := randIntRange(2, 8)
	data := map[string]any{
		"metrics": map[string]any{
			"el": 0, "script": 0, "h": 0, "batt": 0, "perf": 0, "auto": 0,
			"tz": 0, "fp2": 0, "lsubid": 1, "browser": 0, "capabilities": 0,
			"gpu": 0, "dnt": 0, "math": 0, "tts": 0, "input": 0, "canvas": 0,
			"captchainput": 0, "pow": 0,
		},
		"start": nowMs - int64(randIntRange(20, 60)),
		"interaction": map[string]any{
			"clicks": 0, "touches": 0, "keyPresses": 0, "cuts": 0,
			"copies": 0, "pastes": 0, "keyPressTimeIntervals": []any{},
			"mouseClickPositions": []any{}, "keyCycles": []any{}, "mouseCycles": []any{},
			"touchCycles": []any{},
		},
		"scripts": map[string]any{
			"dynamicUrls": []any{"/assets/js/app.js"}, "inlineHashes": []any{},
			"elapsed": 0, "dynamicUrlCount": 1, "inlineHashesCount": 0,
		},
		"history":     map[string]any{"length": historyLen},
		"battery":     map[string]any{},
		"performance": map[string]any{"timing": kiroGenPerf(navStart)},
		"automation": map[string]any{
			"wd":      map[string]any{"properties": map[string]any{"document": []any{}, "window": []any{}, "navigator": []any{}}},
			"phantom": map[string]any{"properties": map[string]any{"window": []any{}}},
		},
		"end":          nowMs,
		"timeZone":     8,
		"flashVersion": nil,
		"plugins":      plugins,
		"dupedPlugins": plugins,
		"screenInfo":   "1440-900-900-30-*-*-*",
		"lsUbid":       fmt.Sprintf("X%s:%d", ubidMain, nowMs/1000),
		"referrer":     "https://view.awsapps.com/",
		"userAgent":    kiroUA()["user-agent"],
		"location":     locationURL,
		"webDriver":    false,
		"capabilities": map[string]any{
			"css": map[string]any{
				"textShadow": 1, "WebkitTextStroke": 1, "boxShadow": 1, "borderRadius": 1,
				"borderImage": 1, "opacity": 1, "transform": 1, "transition": 1,
			},
			"js": map[string]any{
				"audio": true, "geolocation": true, "localStorage": "supported",
				"touch": false, "video": true, "webWorker": true,
			},
			"elapsed": 0,
		},
		"gpu": map[string]any{
			"vendor":     "Google Inc. (Apple)",
			"model":      "ANGLE (Apple, ANGLE Metal Renderer: Apple M4, Unspecified Version)",
			"extensions": kiroGPUExtAny(),
		},
		"dnt": nil,
		"math": map[string]any{
			"tan": "-1.4214488238747245",
			"sin": "0.8178819121159085",
			"cos": "-0.5753861119575491",
		},
		"form": map[string]any{},
		"canvas": map[string]any{
			"hash": canvasHash, "emailHash": nil,
			"histogramBins": kiroHistAny(),
		},
		"token":   map[string]any{"isCompatible": false, "pageHasCaptcha": 0},
		"auth":    map[string]any{"form": map[string]any{"method": "get"}},
		"errors":  []any{},
		"version": "4.0.0",
	}
	raw, _ := json.Marshal(data)
	js := string(raw)
	crc := fmt.Sprintf("%08X", crc32.ChecksumIEEE([]byte(js)))
	plain := crc + "#" + js
	enc := xxteaEncrypt(plain, kiroXXTEAKey)
	b64 := strings.TrimRight(base64.StdEncoding.EncodeToString(enc), "=")
	return "ECdITeCs:" + b64
}

func decodeJWKBase64URL(text string) ([]byte, error) {
	s := strings.TrimSpace(text)
	s = strings.TrimRight(s, "=")
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s + strings.Repeat("=", (4-len(s)%4)%4))
}

// encryptPasswordJWE mirrors core.py encrypt_password_jwe (RSA-OAEP-256 + A256GCM).
func encryptPasswordJWE(password string, publicKey map[string]any) (string, error) {
	nRaw, err := decodeJWKBase64URL(strVal(publicKey["n"]))
	if err != nil {
		return "", fmt.Errorf("解析公钥 n 失败: %w", err)
	}
	eRaw, err := decodeJWKBase64URL(strVal(publicKey["e"]))
	if err != nil {
		return "", fmt.Errorf("解析公钥 e 失败: %w", err)
	}
	eInt := 0
	for _, b := range eRaw {
		eInt = eInt<<8 | int(b)
	}
	if eInt == 0 {
		eInt = 65537
	}
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nRaw), E: eInt}
	kid := strVal(publicKey["kid"])
	protected := map[string]any{
		"alg": "RSA-OAEP-256",
		"kid": kid,
		"enc": "A256GCM",
		"cty": "enc",
		"typ": "application/aws+signin+jwe",
	}
	protectedJSON, _ := json.Marshal(protected)
	now := time.Now().Unix()
	plaintext := map[string]any{
		"iss":      "us-east-1.signin",
		"iat":      now,
		"nbf":      now,
		"jti":      uuidV4(),
		"exp":      now + 300,
		"aud":      "us-east-1.AWSPasswordService",
		"password": password,
	}
	plainJSON, _ := json.Marshal(plaintext)
	cek := make([]byte, 32)
	if _, err := rand.Read(cek); err != nil {
		return "", err
	}
	encKey, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, cek, nil)
	if err != nil {
		return "", err
	}
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, iv, plainJSON, []byte(base64.RawURLEncoding.EncodeToString(protectedJSON)))
	if len(sealed) < gcm.Overhead() {
		return "", fmt.Errorf("JWE 加密结果异常")
	}
	ciphertext := sealed[:len(sealed)-gcm.Overhead()]
	tag := sealed[len(sealed)-gcm.Overhead():]
	return strings.Join([]string{
		base64.RawURLEncoding.EncodeToString(protectedJSON),
		base64.RawURLEncoding.EncodeToString(encKey),
		base64.RawURLEncoding.EncodeToString(iv),
		base64.RawURLEncoding.EncodeToString(ciphertext),
		base64.RawURLEncoding.EncodeToString(tag),
	}, "."), nil
}

func kiroUA() map[string]string {
	return map[string]string{
		"user-agent":         "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		"sec-ch-ua":          `"Chromium";v="131", "Not_A Brand";v="24"`,
		"sec-ch-ua-mobile":   "?0",
		"sec-ch-ua-platform": `"macOS"`,
		"dnt":                "1",
	}
}

func mergeHeaders(base map[string]string, extra map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

var _ = math.Abs
var _ = core.NowISO
