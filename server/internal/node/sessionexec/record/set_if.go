package record

// setIf sets *field to v when it may and says whether that changed it. Only the file of a field's group calls it.
func setIf[T comparable](field *T, v T, may bool) bool {
	if !may || *field == v {
		return false
	}
	*field = v
	return true
}
