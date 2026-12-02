package ptr

func ValueOr[T any](t *T, or T) T {
	if nil == t {
		return or
	}

	return *t
}
