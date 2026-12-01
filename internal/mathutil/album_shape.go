package mathutil

func MakeAlbumShape[T, K any](in [][]T) [][]K {
	if in == nil {
		// Preserve the distinction between nil and empty input.
		return nil
	}

	var total int
	for _, row := range in {
		next := total + len(row)
		if next < total {
			panic("length overflow")
		}
		total = next
	}

	out := make([][]K, len(in))
	data := make([]K, total)
	var offset int
	for i, row := range in {
		end := offset + len(row)
		out[i] = data[offset:end:end]
		offset = end
	}

	return out
}
