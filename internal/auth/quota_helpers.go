package auth

// modelInScope reports whether modelID matches any entry in scope.
func modelInScope(modelID string, scope []string) bool {
	for _, s := range scope {
		if s == modelID {
			return true
		}
	}
	return false
}
