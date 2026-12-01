package mathutil

func OptimalAlbumSize(total int) int {
	if total <= 0 {
		return 0
	}

	const maxsize = 10

	return DivCeil(total, DivCeil(total, maxsize))
}
