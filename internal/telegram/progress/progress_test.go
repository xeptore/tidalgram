package progress_test

import (
	"testing"

	"github.com/gotd/td/telegram/uploader"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xeptore/tidalgram/internal/telegram/progress"
)

func TestUploadProgressIgnoresOlderCallbacks(t *testing.T) {
	t.Parallel()

	const size = 100
	track := &progress.Track{Size: size}
	cover := &progress.Cover{Size: size}
	monitor := progress.NewTrackMonitor(cover, track)
	for _, uploaded := range []int64{size, size - 1} {
		state := uploader.ProgressState{Uploaded: uploaded} //nolint:exhaustruct_v5
		require.NoError(t, track.Chunk(t.Context(), state))
		require.NoError(t, cover.Chunk(t.Context(), state))
	}

	assert.Equal(t, 100, monitor.Percent())
}

func TestBatchProgressWithEmptyAndReplacedSlots(t *testing.T) {
	t.Parallel()

	monitor := progress.NewBatchMonitor(2)
	assert.Zero(t, monitor.Percent())

	track := &progress.Track{Size: 100}
	track.Finish()
	monitor.Set(0, track, nil)
	assert.Equal(t, 100, monitor.Percent())

	monitor.Set(0, &progress.Track{Size: 100}, nil)
	assert.Zero(t, monitor.Percent())
}
