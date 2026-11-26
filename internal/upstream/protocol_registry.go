package upstream

type ProtocolRegistry struct {
	bundles map[string]ProtocolAdapterBundle
}

func NewProtocolRegistry() *ProtocolRegistry {
	return &ProtocolRegistry{bundles: make(map[string]ProtocolAdapterBundle)}
}

func (r *ProtocolRegistry) Register(bundleKey string, bundle ProtocolAdapterBundle) {
	if bundleKey == "" {
		panic("upstream: protocol bundle key must not be empty")
	}
	if _, exists := r.bundles[bundleKey]; exists {
		panic("upstream: duplicate protocol bundle: " + bundleKey)
	}
	r.bundles[bundleKey] = bundle
}

func (r *ProtocolRegistry) Get(bundleKey string) (ProtocolAdapterBundle, bool) {
	bundle, ok := r.bundles[bundleKey]
	return bundle, ok
}
