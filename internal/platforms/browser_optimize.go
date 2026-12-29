package platforms

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

// browserAdBlockedURLPatterns blocks third-party ads/analytics.
var browserAdBlockedURLPatterns = []string{
	"*google-analytics.com/*", "*googletagmanager.com/*", "*doubleclick.net/*",
	"*googlesyndication.com/*", "*connect.facebook.net/*", "*facebook.com/tr/*",
	"*hotjar.com/*", "*clarity.ms/*", "*segment.io/*", "*segment.com/*",
	"*amplitude.com/*", "*mixpanel.com/*", "*app-measurement.com/*",
}

// browserTelemetryBlockedURLPatterns blocks Sentry and Cloudflare Insights
// reporting. Cloudflare challenge/Turnstile assets are intentionally excluded
// so verification still works when this switch is enabled.
var browserTelemetryBlockedURLPatterns = []string{
	"*sentry.io/*", "*sentry-cdn.com/*", "*cloudflareinsights.com/*",
	"*cloudflare.com/cdn-cgi/rum/*", "*a.nel.cloudflare.com/*",
	"*browser-intake-datadoghq.com/*", "*content-autofill.googleapis.com/*",
}

func browserOptimizeEnabled() bool {
	return strings.TrimSpace(os.Getenv("BROWSER_OPTIMIZE")) != "0"
}

func browserBlockResourcesEnabled() bool {
	return browserOptimizeEnabled() && strings.TrimSpace(os.Getenv("BROWSER_BLOCK_RESOURCES")) != "0"
}

// browserCacheDir returns the optional shared disk cache directory used when
// persistent profiles are disabled. Normal launches keep their own profile
// directory, so cookies, storage, and cache stay coherent per account.
func browserCacheDir() string {
	if v := strings.TrimSpace(os.Getenv("BROWSER_CACHE_DIR")); v != "" {
		return v
	}
	return filepath.Join(core.ProjectRoot(), "data", "browser-cache")
}

// browserOptimizationFlags returns Chrome flags that suppress telemetry and
// background updater traffic without disabling rendering or site features.
func browserOptimizationFlags() []chromedp.ExecAllocatorOption {
	if !browserOptimizeEnabled() {
		return nil
	}
	return []chromedp.ExecAllocatorOption{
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
		// A fresh Chrome profile otherwise downloads ~40 MB of Optimization
		// Guide on-device models plus component/extension packages in the
		// background. Those bytes never belong to the target page but are
		// billed by the proxy on every new per-account profile.
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-optimization-guide-model-downloads-for-benchmarking", true),
		chromedp.Flag("disable-features", "OptimizationHints,AutofillServerCommunication,Translate,MediaRouter,InterestFeedContentSuggestions"),
	}
}

// applyBrowserNetworkBlocking installs the configured CDP resource blocking
// on the page target. URL patterns handle ads/telemetry; Fetch interception
// handles images, fonts and media by resource type.
func applyBrowserNetworkBlocking(ctx context.Context) {
	if !browserBlockResourcesEnabled() {
		return
	}
	settings := providers.BrowserResourceSettings()
	patterns := make([]string, 0, len(browserAdBlockedURLPatterns)+len(browserTelemetryBlockedURLPatterns))
	if settings[providers.BrowserBlockAdsKey] {
		patterns = append(patterns, browserAdBlockedURLPatterns...)
	}
	if settings[providers.BrowserBlockTelemetryKey] {
		patterns = append(patterns, browserTelemetryBlockedURLPatterns...)
	}
	if len(patterns) > 0 {
		_ = chromedp.Run(ctx, network.Enable(), network.SetBlockedURLs(patterns))
	}

	types := make([]network.ResourceType, 0, 3)
	if settings[providers.BrowserBlockImagesKey] {
		types = append(types, network.ResourceTypeImage)
	}
	if settings[providers.BrowserBlockFontsKey] {
		types = append(types, network.ResourceTypeFont)
	}
	if settings[providers.BrowserBlockMediaKey] {
		types = append(types, network.ResourceTypeMedia)
	}
	if len(types) == 0 {
		return
	}
	requestPatterns := make([]*fetch.RequestPattern, 0, len(types))
	for _, resourceType := range types {
		requestPatterns = append(requestPatterns, &fetch.RequestPattern{
			ResourceType: resourceType,
			RequestStage: fetch.RequestStageRequest,
		})
	}
	var failMu sync.Mutex
	chromedp.ListenTarget(ctx, func(ev interface{}) {
		paused, ok := ev.(*fetch.EventRequestPaused)
		if !ok {
			return
		}
		requestID := paused.RequestID
		go func() {
			failMu.Lock()
			defer failMu.Unlock()
			_ = chromedp.Run(ctx, fetch.FailRequest(requestID, network.ErrorReasonBlockedByClient))
		}()
	})
	_ = chromedp.Run(ctx, fetch.Enable().WithPatterns(requestPatterns))
}
