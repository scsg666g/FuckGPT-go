package providers

// chainThroughFront returns a local relay URL that forwards through front then upstream.
// Implemented in proxy_relay.go; fallback returns the upstream URL unchanged.
var chainThroughFrontImpl func(front, upstream string) string

func chainThroughFront(front, upstream string) string {
	if chainThroughFrontImpl != nil {
		return chainThroughFrontImpl(front, upstream)
	}
	return upstream
}
