package platforms

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	cdpEmulation "github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"fuckgpt-go/internal/core"
)

type browserRegionProfile struct {
	Timezone       string
	Locale         string
	AcceptLanguage string
}

var browserRegionProfiles = map[string]browserRegionProfile{
	"US": {Timezone: "America/New_York", Locale: "en-US", AcceptLanguage: "en-US,en;q=0.9"},
	"CA": {Timezone: "America/Toronto", Locale: "en-CA", AcceptLanguage: "en-CA,en;q=0.9"},
	"GB": {Timezone: "Europe/London", Locale: "en-GB", AcceptLanguage: "en-GB,en;q=0.9"},
	"UK": {Timezone: "Europe/London", Locale: "en-GB", AcceptLanguage: "en-GB,en;q=0.9"},
	"DE": {Timezone: "Europe/Berlin", Locale: "de-DE", AcceptLanguage: "de-DE,de;q=0.9,en;q=0.8"},
	"FR": {Timezone: "Europe/Paris", Locale: "fr-FR", AcceptLanguage: "fr-FR,fr;q=0.9,en;q=0.8"},
	"NL": {Timezone: "Europe/Amsterdam", Locale: "nl-NL", AcceptLanguage: "nl-NL,nl;q=0.9,en;q=0.8"},
	"ES": {Timezone: "Europe/Madrid", Locale: "es-ES", AcceptLanguage: "es-ES,es;q=0.9,en;q=0.8"},
	"IT": {Timezone: "Europe/Rome", Locale: "it-IT", AcceptLanguage: "it-IT,it;q=0.9,en;q=0.8"},
	"SE": {Timezone: "Europe/Stockholm", Locale: "sv-SE", AcceptLanguage: "sv-SE,sv;q=0.9,en;q=0.8"},
	"PL": {Timezone: "Europe/Warsaw", Locale: "pl-PL", AcceptLanguage: "pl-PL,pl;q=0.9,en;q=0.8"},
	"JP": {Timezone: "Asia/Tokyo", Locale: "ja-JP", AcceptLanguage: "ja-JP,ja;q=0.9,en;q=0.8"},
	"SG": {Timezone: "Asia/Singapore", Locale: "en-SG", AcceptLanguage: "en-SG,en;q=0.9"},
	"HK": {Timezone: "Asia/Hong_Kong", Locale: "zh-HK", AcceptLanguage: "zh-HK,zh;q=0.9,en;q=0.8"},
	"TW": {Timezone: "Asia/Taipei", Locale: "zh-TW", AcceptLanguage: "zh-TW,zh;q=0.9,en;q=0.8"},
	"KR": {Timezone: "Asia/Seoul", Locale: "ko-KR", AcceptLanguage: "ko-KR,ko;q=0.9,en;q=0.8"},
	"IN": {Timezone: "Asia/Kolkata", Locale: "en-IN", AcceptLanguage: "en-IN,en;q=0.9"},
	"AU": {Timezone: "Australia/Sydney", Locale: "en-AU", AcceptLanguage: "en-AU,en;q=0.9"},
	"BR": {Timezone: "America/Sao_Paulo", Locale: "pt-BR", AcceptLanguage: "pt-BR,pt;q=0.9,en;q=0.8"},
	"MX": {Timezone: "America/Mexico_City", Locale: "es-MX", AcceptLanguage: "es-MX,es;q=0.9,en;q=0.8"},
}

type browserProfile struct {
	Key                 string
	Region              string
	Timezone            string
	Locale              string
	AcceptLanguage      string
	UserAgent           string
	NavigatorPlatform   string
	UAPlatform          string
	UAPlatformVersion   string
	Architecture        string
	Bitness             string
	ViewportWidth       int64
	ViewportHeight      int64
	ScreenWidth         int64
	ScreenHeight        int64
	DeviceScaleFactor   float64
	HardwareConcurrency int64
}

func normalizeBrowserRegion(raw string) string {
	region := strings.ToUpper(strings.TrimSpace(raw))
	if region == "" {
		region = strings.ToUpper(strings.TrimSpace(os.Getenv("BROWSER_REGION")))
	}
	if region == "" {
		region = "US"
	}
	if idx := strings.IndexAny(region, "-_ "); idx > 0 {
		region = region[:idx]
	}
	if region == "UK" {
		region = "GB"
	}
	if _, ok := browserRegionProfiles[region]; !ok {
		return "US"
	}
	return region
}

func browserAllowGoSentinel() bool {
	return strings.TrimSpace(os.Getenv("BROWSER_ALLOW_GO_SENTINEL")) == "1"
}

func browserProfileHash(text string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return fmt.Sprintf("%016x", h.Sum64())
}

func browserProfileSeed(proxy, email, platform, userDataDir string) string {
	return strings.Join([]string{
		strings.TrimSpace(proxy),
		strings.ToLower(strings.TrimSpace(email)),
		strings.TrimSpace(platform),
		strings.TrimSpace(userDataDir),
	}, "|")
}

var browserChromeVersionRE = regexp.MustCompile(`Chrome/(\d+)\.(\d+)\.(\d+)\.(\d+)`)

func browserUAInfo(userAgent string) (navigatorPlatform, uaPlatform, platformVersion, architecture, bitness, major, full string) {
	lower := strings.ToLower(userAgent)
	switch {
	case strings.Contains(lower, "windows"):
		navigatorPlatform, uaPlatform, platformVersion = "Win32", "Windows", "10.0.0"
		architecture, bitness = "x86", "64"
	case strings.Contains(lower, "macintosh") || strings.Contains(lower, "mac os x"):
		navigatorPlatform, uaPlatform, platformVersion = "MacIntel", "macOS", "14.0.0"
		architecture, bitness = "x86", "64"
	case strings.Contains(lower, "android"):
		navigatorPlatform, uaPlatform, platformVersion = "Linux armv8l", "Android", "14.0.0"
		architecture, bitness = "arm", ""
	case strings.Contains(lower, "linux"):
		navigatorPlatform, uaPlatform, platformVersion = "Linux x86_64", "Linux", "6.0.0"
		architecture, bitness = "x86", "64"
	default:
		navigatorPlatform, uaPlatform, platformVersion = "Win32", "Windows", "10.0.0"
		architecture, bitness = "x86", "64"
	}
	major, full = "159", "159.0.0.0"
	if match := browserChromeVersionRE.FindStringSubmatch(userAgent); len(match) == 5 {
		major = match[1]
		full = strings.Join(match[1:], ".")
	}
	return
}

func browserViewportFromSeed(seed string) (width, height int64, scale float64, hardware int64) {
	profiles := [][3]int64{
		{1366, 768, 1},
		{1440, 900, 1},
		{1536, 864, 1},
		{1600, 900, 1},
		{1920, 1080, 1},
	}
	// Stable per-profile selection; viewport must not change on every retry.
	idx := int(fnvHash32(seed) % uint32(len(profiles)))
	selected := profiles[idx]
	scale = 1
	if selected[0] == 1536 {
		scale = 1.25
	}
	hardwareChoices := []int64{4, 8, 8, 12, 16}
	hardware = hardwareChoices[int(fnvHash32(seed+"|cpu")%uint32(len(hardwareChoices)))]
	return selected[0], selected[1], scale, hardware
}

func fnvHash32(text string) uint32 {
	var h uint32 = 2166136261
	for _, r := range text {
		h ^= uint32(r)
		h *= 16777619
	}
	return h
}

func parseBrowserViewport(raw string) (int64, int64, bool) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(raw)), "x")
	if len(parts) != 2 {
		return 0, 0, false
	}
	w, errW := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	h, errH := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if errW != nil || errH != nil || w < 800 || h < 600 || w > 3840 || h > 2160 {
		return 0, 0, false
	}
	return w, h, true
}

func buildBrowserProfile(userAgent, region, seed string, ctx *registerContext) browserProfile {
	userAgent = strings.TrimSpace(userAgent)
	if userAgent == "" {
		userAgent = chatGPTProtocolUA
	}
	region = normalizeBrowserRegion(region)
	reg := browserRegionProfiles[region]
	navPlatform, uaPlatform, platformVersion, arch, bitness, _, _ := browserUAInfo(userAgent)
	width, height, scale, hardware := browserViewportFromSeed(seed)

	p := browserProfile{
		Key:                 seed,
		Region:              region,
		Timezone:            reg.Timezone,
		Locale:              reg.Locale,
		AcceptLanguage:      reg.AcceptLanguage,
		UserAgent:           userAgent,
		NavigatorPlatform:   navPlatform,
		UAPlatform:          uaPlatform,
		UAPlatformVersion:   platformVersion,
		Architecture:        arch,
		Bitness:             bitness,
		ViewportWidth:       width,
		ViewportHeight:      height,
		ScreenWidth:         width,
		ScreenHeight:        height + 120,
		DeviceScaleFactor:   scale,
		HardwareConcurrency: hardware,
	}
	if ctx != nil {
		if v := ctx.extraString("browser_region", ""); v != "" {
			p.Region = normalizeBrowserRegion(v)
			reg = browserRegionProfiles[p.Region]
			p.Timezone, p.Locale, p.AcceptLanguage = reg.Timezone, reg.Locale, reg.AcceptLanguage
		}
		if v := ctx.extraString("browser_timezone", ""); v != "" {
			p.Timezone = v
		}
		if v := ctx.extraString("browser_locale", ""); v != "" {
			p.Locale = v
			p.AcceptLanguage = browserAcceptLanguage(v)
		}
		if v := ctx.extraString("browser_accept_language", ""); v != "" {
			p.AcceptLanguage = v
		}
		if v := ctx.extraString("browser_platform", ""); v != "" {
			p.NavigatorPlatform = v
		}
		if w, h, ok := parseBrowserViewport(ctx.extraString("browser_viewport", "")); ok {
			p.ViewportWidth, p.ViewportHeight = w, h
			p.ScreenWidth, p.ScreenHeight = w, h+120
		}
		if v := ctx.extraString("browser_device_scale", ""); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0.75 && f <= 3 {
				p.DeviceScaleFactor = f
			}
		}
		if v := ctx.extraString("browser_hardware_concurrency", ""); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 2 && n <= 32 {
				p.HardwareConcurrency = n
			}
		}
	}
	if p.AcceptLanguage == "" {
		p.AcceptLanguage = browserAcceptLanguage(p.Locale)
	}
	return p
}

func browserAcceptLanguage(locale string) string {
	locale = strings.TrimSpace(locale)
	if locale == "" {
		return "en-US,en;q=0.9"
	}
	base := strings.SplitN(strings.ReplaceAll(locale, "_", "-"), "-", 2)[0]
	if strings.EqualFold(base, locale) {
		return locale + "," + base + ";q=0.9"
	}
	return locale + "," + base + ";q=0.9,en;q=0.8"
}

func browserProfileForContext(ctx *registerContext, userAgent string) browserProfile {
	region := ""
	if ctx != nil {
		region = firstNonEmptyStr(ctx.extraString("browser_region", ""), ctx.extraString("region", ""))
	}
	seed := ""
	if ctx != nil {
		seed = browserProfileSeed(ctx.Proxy, ctx.Email, ctx.Platform, ctx.extraString("chrome_user_data_dir", ""))
	}
	return buildBrowserProfile(userAgent, region, seed, ctx)
}

func browserProfileForSeed(userAgent, region, seed string) browserProfile {
	return buildBrowserProfile(userAgent, region, seed, nil)
}

func (p browserProfile) userAgentMetadata() *cdpEmulation.UserAgentMetadata {
	_, _, _, _, _, major, full := browserUAInfo(p.UserAgent)
	return &cdpEmulation.UserAgentMetadata{
		Brands: []*cdpEmulation.UserAgentBrandVersion{
			{Brand: "Not_A Brand", Version: "24"},
			{Brand: "Chromium", Version: major},
			{Brand: "Google Chrome", Version: major},
		},
		FullVersionList: []*cdpEmulation.UserAgentBrandVersion{
			{Brand: "Not_A Brand", Version: "24.0.0.0"},
			{Brand: "Chromium", Version: full},
			{Brand: "Google Chrome", Version: full},
		},
		Platform:        p.UAPlatform,
		PlatformVersion: p.UAPlatformVersion,
		Architecture:    p.Architecture,
		Model:           "",
		Mobile:          false,
		Bitness:         p.Bitness,
		Wow64:           false,
	}
}

func applyBrowserProfile(ctx context.Context, profile browserProfile) {
	_ = chromedp.Run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		if profile.Timezone != "" {
			_ = cdpEmulation.SetTimezoneOverride(profile.Timezone).Do(c)
		}
		if profile.Locale != "" {
			_ = cdpEmulation.SetLocaleOverride().WithLocale(strings.ReplaceAll(profile.Locale, "-", "_")).Do(c)
		}
		ua := cdpEmulation.SetUserAgentOverride(profile.UserAgent)
		if profile.AcceptLanguage != "" {
			ua = ua.WithAcceptLanguage(profile.AcceptLanguage)
		}
		if profile.NavigatorPlatform != "" {
			ua = ua.WithPlatform(profile.NavigatorPlatform)
		}
		ua = ua.WithUserAgentMetadata(profile.userAgentMetadata())
		_ = ua.Do(c)
		if profile.ViewportWidth > 0 && profile.ViewportHeight > 0 {
			_ = cdpEmulation.SetDeviceMetricsOverride(profile.ViewportWidth, profile.ViewportHeight, profile.DeviceScaleFactor, false).
				WithScreenWidth(profile.ScreenWidth).
				WithScreenHeight(profile.ScreenHeight).
				Do(c)
		}
		if profile.HardwareConcurrency > 0 {
			_ = cdpEmulation.SetHardwareConcurrencyOverride(profile.HardwareConcurrency).Do(c)
		}
		return nil
	}))
}

// acquirePersistentBrowserProfile gives each account/proxy pair a stable
// profile directory. If the same profile is already in use by another task,
// fall back to an ephemeral profile instead of blocking or corrupting Chrome's
// user-data-dir.
func acquirePersistentBrowserProfile(key string) (string, func()) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(os.Getenv("BROWSER_PERSIST_PROFILE")) == "0" {
		return "", func() {}
	}
	dir := filepath.Join(core.ProjectRoot(), "data", "browser-profiles", browserProfileHash(key))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", func() {}
	}
	lockPath := filepath.Join(dir, "profile.lock")
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "pid=%d\nstarted=%s\n", os.Getpid(), time.Now().Format(time.RFC3339))
			_ = f.Close()
			return dir, func() { _ = os.Remove(lockPath) }
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > 2*time.Hour {
			_ = os.Remove(lockPath)
			continue
		}
		return "", func() {}
	}
	return "", func() {}
}
