package platforms

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"fuckgpt-go/internal/core"
)

// browserBlockedURLPatterns lists heavy/irrelevant resources that our automation
// never needs: images, fonts, media and analytics/telemetry endpoints. Blocking
// them via CDP cuts proxy-service traffic substantially without affecting DOM
// based automation (clicks/evaluations read the DOM, not pixels).
var browserBlockedURLPatterns = []string{
	// images
	"*.png*", "*.jpg*", "*.jpeg*", "*.gif*", "*.webp*", "*.svg*", "*.ico*", "*.bmp*", "*.avif*",
	// fonts
	"*.woff*", "*.ttf*", "*.otf*", "*.eot*",
	// media
	"*.mp4*", "*.webm*", "*.mp3*", "*.ogg*", "*.m4a*", "*.mov*",
	// analytics / telemetry / session replay
	"*google-analytics.com/*", "*googletagmanager.com/*", "*doubleclick.net/*",
	"*connect.facebook.net/*", "*facebook.com/tr/*", "*hotjar.com/*", "*clarity.ms/*",
	"*segment.io/*", "*segment.com/*", "*sentry.io/*", "*statsig.com/*", "*statsigapi.net/*",
	"*datadoghq.com/*", "*amplitude.com/*", "*mixpanel.com/*", "*intercom.io/*",
	"*bugsnag.com/*", "*rollbar.com/*", "*app-measurement.com/*",
	// Chrome background service endpoints (not needed by our automation flows)
	"*clients2.google.com/*", "*www.google.com/*", "*www.gstatic.com/*",
	"*content-autofill.googleapis.com/*", "*update.googleapis.com/*",
	"*safebrowsing.googleapis.com/*", "*optimizationguide-pa.googleapis.com/*",
}

func browserOptimizeEnabled() bool {
	return strings.TrimSpace(os.Getenv("BROWSER_OPTIMIZE")) != "0"
}

func browserBlockResourcesEnabled() bool {
	return browserOptimizeEnabled() && strings.TrimSpace(os.Getenv("BROWSER_BLOCK_RESOURCES")) != "0"
}

// browserCacheDir returns the shared disk cache directory used to reuse static
// assets (JS/CSS bundles) across browser launches/accounts. Cookies and storage
// remain isolated per launch because each launch keeps its own user-data-dir.
func browserCacheDir() string {
	if v := strings.TrimSpace(os.Getenv("BROWSER_CACHE_DIR")); v != "" {
		return v
	}
	return filepath.Join(core.ProjectRoot(), "data", "browser-cache")
}

// browserOptimizationFlags returns Chrome flags that suppress background
// networking/telemetry and disable image rendering & remote fonts.
func browserOptimizationFlags() []chromedp.ExecAllocatorOption {
	if !browserOptimizeEnabled() {
		return nil
	}
	return []chromedp.ExecAllocatorOption{
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-component-update", true),
		chromedp.Flag("disable-domain-reliability", true),
		chromedp.Flag("disable-sync", true),
		chromedp.Flag("disable-default-apps", true),
		chromedp.Flag("disable-client-side-phishing-detection", true),
		chromedp.Flag("safebrowsing-disable-auto-update", true),
		chromedp.Flag("no-pings", true),
		chromedp.Flag("disable-breakpad", true),
		chromedp.Flag("metrics-recording-only", true),
		chromedp.Flag("disable-translate", true),
		chromedp.Flag("disable-features", "site-per-process,Translate,BlinkGenPropertyTrees,BackForwardCache,AcceptCHFrame,MediaRouter,OptimizationHints,InterestFeedContentSuggestions,CalculateNativeWinOcclusion,AttributionReportingCrossAppWeb,PrivacySandboxSettings4"),
		chromedp.Flag("blink-settings", "imagesEnabled=false"),
		chromedp.Flag("disable-remote-fonts", true),
	}
}

// applyBrowserNetworkBlocking installs CDP URL blocking on the page target.
func applyBrowserNetworkBlocking(ctx context.Context) {
	if !browserBlockResourcesEnabled() {
		return
	}
	_ = chromedp.Run(ctx, network.Enable(), network.SetBlockedURLs(browserBlockedURLPatterns))
}
