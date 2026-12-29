package record

// SetIf sets *field to v when it may and says whether that changed it.
func SetIf[T comparable](field *T, v T, may bool) bool {
	if !may || *field == v {
		return false
	}
	*field = v
	return true
}
