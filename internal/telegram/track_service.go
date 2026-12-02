package telegram

import (
	"context"
	"errors"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/tidal/types"
)

// TrackMetaCache stores track metadata separately from Telegram media.
// Keys are track:<trackID>:metadata. A write failure is not fatal.
type TrackMetaCache interface {
	Lookup(trackID string) (types.StoredTrack, bool)
	Put(trackID string, meta types.StoredTrack) error
}

// UploadedDocumentCache stores one Telegram document per track and content
// digest. Put replaces that digest and deletes every other digest for the
// track. A write failure is not fatal after a successful send.
type UploadedDocumentCache interface {
	LookupUploadedDocument(trackID string, digest string) (UploadedDocument, bool, error)
	uploadedDocumentWriter
}

type uploadedDocumentWriter interface {
	PutUploadedDocument(trackID string, digest string, doc UploadedDocument) error
}

// TrackAudio is the on-disk audio that would be uploaded, plus its cover.
type TrackAudio struct {
	Path      string
	CoverPath string
}

// TrackProvider loads track metadata and the final audio file.
type TrackProvider interface {
	TrackMeta(ctx context.Context, trackID string) (types.StoredTrack, error)
	TrackAudio(ctx context.Context, trackID string) (TrackAudio, error)
}

// TrackUpload is one track's metadata and files, used to send or upload audio.
type TrackUpload struct {
	ID        string
	AudioPath string
	CoverPath string
	Info      types.StoredTrack
}

// TrackSender uploads audio, resends a cached document, and refreshes an
// expired file reference from the message that contains it.
type TrackSender interface {
	SendUploadedDocument(
		ctx context.Context,
		logger zerolog.Logger,
		peer InputPeer,
		uploaded UploadedDocument,
		track TrackUpload,
	) error
	UploadAndSend(
		ctx context.Context,
		logger zerolog.Logger,
		peer InputPeer,
		track TrackUpload,
	) (UploadedDocument, error)
	documentRefresher
}

// TrackService sends a downloaded track to Telegram, reusing a previous
// upload when the audio bytes are unchanged.
type TrackService struct {
	logger zerolog.Logger
	meta   TrackMetaCache
	docs   UploadedDocumentCache
	tracks TrackProvider
	sender TrackSender
}

var (
	_ TrackMetaCache        = (*memoryTrackMetaCache)(nil)
	_ UploadedDocumentCache = (*Storage)(nil)
	_ TrackProvider         = (*downloadsTrackProvider)(nil)
	_ TrackSender           = (*Uploader)(nil)
)

func NewTrackService(
	logger zerolog.Logger,
	meta TrackMetaCache,
	docs UploadedDocumentCache,
	tracks TrackProvider,
	sender TrackSender,
) *TrackService {
	return &TrackService{
		logger: logger,
		meta:   meta,
		docs:   docs,
		tracks: tracks,
		sender: sender,
	}
}

func (s *TrackService) SendTrack(ctx context.Context, peer InputPeer, trackID string) error {
	if len(trackID) == 0 {
		return errors.New("track id is empty")
	}
	if nil == peer.InputPeerClass {
		return errors.New("telegram peer is empty")
	}

	logger := s.logger.With().Str("track_id", trackID).Logger()

	meta, ok := s.meta.Lookup(trackID)
	if !ok {
		fetched, err := s.tracks.TrackMeta(ctx, trackID)
		if nil != err {
			return fmt.Errorf("fetch track metadata: %w", err)
		}

		meta = fetched
		if err := s.meta.Put(trackID, meta); nil != err {
			logger.Warn().Err(err).Msg("failed to cache track metadata")
		}
	}

	audio, err := s.tracks.TrackAudio(ctx, trackID)
	if nil != err {
		return fmt.Errorf("download track audio: %w", err)
	}

	digest, err := FileSHA256(ctx, logger, audio.Path)
	if nil != err {
		return fmt.Errorf("hash track audio: %w", err)
	}

	track := TrackUpload{
		ID:        trackID,
		AudioPath: audio.Path,
		CoverPath: audio.CoverPath,
		Info:      meta,
	}

	uploaded, ok, err := s.docs.LookupUploadedDocument(trackID, digest)
	if nil != err {
		return fmt.Errorf("read cached telegram document: %w", err)
	}
	if !ok {
		logger.Debug().Msg("No cached Telegram document for track audio")
		// The bot runs one download job at a time, so a miss here is not single-flighted.
		return s.uploadAndRemember(
			ctx,
			logger,
			peer,
			track,
			digest,
		)
	}

	logger.Debug().Msg("Sending cached Telegram document")
	err = s.sender.SendUploadedDocument(
		ctx,
		logger,
		peer,
		uploaded,
		track,
	)
	if nil == err {
		return nil
	}
	if !IsFileReferenceError(err) {
		return fmt.Errorf("send cached telegram document: %w", err)
	}

	refreshed, err := recoverUploadedDocument(
		ctx,
		logger,
		s.sender,
		s.docs,
		trackID,
		digest,
		uploaded,
	)
	if err != nil {
		return err
	}
	if refreshed == nil {
		return s.uploadAndRemember(
			ctx,
			logger,
			peer,
			track,
			digest,
		)
	}
	if err := s.sender.SendUploadedDocument(
		ctx,
		logger,
		peer,
		*refreshed,
		track,
	); err != nil {
		return fmt.Errorf("send refreshed telegram document: %w", err)
	}

	return nil
}

func (s *TrackService) uploadAndRemember(
	ctx context.Context,
	logger zerolog.Logger,
	peer InputPeer,
	track TrackUpload,
	digest string,
) error {
	uploaded, err := s.sender.UploadAndSend(
		ctx,
		logger,
		peer,
		track,
	)
	if nil != err {
		return fmt.Errorf("upload track to telegram: %w", err)
	}

	rememberUploadedDocument(
		logger,
		s.docs,
		track.ID,
		digest,
		uploaded,
	)

	return nil
}

type documentRefresher interface {
	RefreshUploadedDocument(
		ctx context.Context,
		logger zerolog.Logger,
		document UploadedDocument,
	) (UploadedDocument, error)
}

func recoverUploadedDocument(
	ctx context.Context,
	logger zerolog.Logger,
	sender documentRefresher,
	docs uploadedDocumentWriter,
	trackID, digest string,
	uploaded UploadedDocument,
) (*UploadedDocument, error) {
	logger.Debug().Msg("Refreshing expired Telegram document reference")
	refreshed, err := sender.RefreshUploadedDocument(ctx, logger, uploaded)
	if err != nil {
		if IsMessageNotAccessible(err) {
			logger.Debug().Msg("Telegram reference message is inaccessible, uploading again")
			return nil, nil
		}

		return nil, fmt.Errorf("refresh telegram document reference: %w", err)
	}

	rememberUploadedDocument(
		logger,
		docs,
		trackID,
		digest,
		refreshed,
	)

	return &refreshed, nil
}

func rememberUploadedDocument(
	logger zerolog.Logger,
	docs uploadedDocumentWriter,
	trackID string,
	digest string,
	doc UploadedDocument,
) {
	if err := docs.PutUploadedDocument(trackID, digest, doc); err != nil {
		logger.Warn().
			Str("content_sha256", digest).
			Str("cache_key", TelegramAudioCacheKey(trackID, digest)).
			Int64("telegram_document_id", doc.ID).
			Int("telegram_message_id", doc.MessageID).
			Err(err).
			Msg("failed to cache uploaded Telegram document")
	}
}
