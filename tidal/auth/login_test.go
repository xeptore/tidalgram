package auth_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xeptore/tidalgram/tidal/auth"
)

type loginTransport struct{}

func (loginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{ //nolint:exhaustruct_v5
		StatusCode: http.StatusOK,
		Body: io.NopCloser(strings.NewReader(
			`{"deviceCode":"device","userCode":"user","verificationUri":"example.com","expiresIn":60,"interval":5}`,
		)),
		Request: req,
	}, nil
}

func TestLoginWorkerExitsWhenCallerDoesNotReceive(t *testing.T) {
	t.Parallel()

	logger := zerolog.Nop()
	client, err := auth.New(logger, t.TempDir(), loginTransport{})
	require.NoError(t, err)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		_, result, err := client.InitiateLoginFlow(ctx, logger)
		require.NoError(t, err)

		cancel()
		synctest.Wait()
		assert.Len(t, result, 1)
		select {
		case err := <-result:
			require.ErrorIs(t, err, context.Canceled)
		default:
			t.Fatal("canceled login did not publish its result")
		}
		_, open := <-result
		require.False(t, open)
	})
}
