package telegram

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/message/html"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/telegram/query"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/mathutil"
	"github.com/xeptore/tidalgram/internal/telegram/progress"
	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

const MaxPartSize = constant.UploadMaxPartSize

var (
	ErrUnauthorized = errors.New("telegram: unauthorized")
	ErrPeerNotFound = errors.New("telegram: peer not found")
)

type uploadMonitor interface {
	Percent() int
}

type Uploader struct {
	storage   *Storage
	client    *tg.Client
	pool      *dcPool
	close     func() error
	conf      config.Telegram
	peer      InputPeer
	logger    zerolog.Logger
	metaCache TrackMetaCache
	docCache  UploadedDocumentCache
}

type InputPeer struct {
	InputPeerClass tg.InputPeerClass

	isChannel bool
}

func (p *InputPeer) ReadHistory(ctx context.Context, client *tg.Client) error {
	if p.isChannel {
		inputChannel, ok := p.InputPeerClass.(*tg.InputPeerChannel)
		if !ok || inputChannel == nil {
			return fmt.Errorf("invalid channel peer: %T", p.InputPeerClass)
		}

		_, err := client.ChannelsReadHistory(ctx, &tg.ChannelsReadHistoryRequest{
			Channel: &tg.InputChannel{
				ChannelID:  inputChannel.ChannelID,
				AccessHash: inputChannel.AccessHash,
			},
			MaxID: 0,
		})
		if nil != err {
			return fmt.Errorf("read history: %w", err)
		}

		return nil
	}

	_, err := client.MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{
		Peer:  p.InputPeerClass,
		MaxID: 0,
	})
	if nil != err {
		return fmt.Errorf("read history: %w", err)
	}

	return nil
}

func NewUploader(ctx context.Context, logger zerolog.Logger, conf config.Telegram) (_ *Uploader, err error) {
	storage, err := NewStorage(conf.Storage.Path)
	if nil != err {
		return nil, fmt.Errorf("create storage: %w", err)
	}

	defer func() {
		if nil != err {
			err = errors.Join(err, storage.Close())
		}
	}()

	opts, err := newClientOptions(
		ctx,
		logger,
		storage,
		conf,
	)
	if nil != err {
		return nil, fmt.Errorf("get client options: %w", err)
	}

	waiter := newWaiterMiddleware(logger)
	opts.Middlewares = []telegram.Middleware{
		waiter,
		newRateLimitMiddleware(),
	}

	client := telegram.NewClient(conf.AppID, conf.AppHash, *opts)

	stop, err := connect(
		ctx,
		logger,
		client,
		waiter,
	)
	if nil != err {
		return nil, fmt.Errorf("connect to telegram: %w", err)
	}

	defer func() {
		if nil != err {
			err = errors.Join(err, stop())
		}
	}()

	status, err := client.Auth().Status(ctx)
	if nil != err {
		return nil, fmt.Errorf("get auth status: %w", err)
	}
	if !status.Authorized {
		return nil, ErrUnauthorized
	}

	user, err := client.Self(ctx)
	if nil != err {
		return nil, fmt.Errorf("get self: %w", err)
	}
	logger.Info().Int64("id", user.ID).Msg("Got self")

	const maxRecoveryElapsedTime = 5 * time.Minute
	pool := newDCPool(
		client,
		int64(conf.Upload.PoolSize),
		logger,
		newPoolMiddlewares(ctx, logger, maxRecoveryElapsedTime)...,
	)
	defer func() {
		if nil != err {
			err = errors.Join(err, pool.Close())
		}
	}()

	tgClient := pool.Default()

	var peer InputPeer

	err = query.
		GetDialogs(tgClient).
		ForEach(ctx, func(ctx context.Context, elem dialogs.Elem) error {
			var dialogKey dialogs.DialogKey
			if err := dialogKey.FromInputPeer(elem.Peer); nil != err {
				return fmt.Errorf("get dialog key: %w", err)
			}

			var kind string
			switch dialogKey.Kind {
			case dialogs.User:
				kind = "user"
			case dialogs.Chat:
				kind = "chat"
			case dialogs.Channel:
				kind = "channel"
			default:
				return fmt.Errorf("invalid peer kind: %d", dialogKey.Kind)
			}

			if dialogKey.ID != conf.Upload.Peer.ID || kind != conf.Upload.Peer.Kind {
				return nil
			}

			peer = InputPeer{
				InputPeerClass: elem.Peer,
				isChannel:      dialogKey.Kind == dialogs.Channel,
			}

			return os.ErrExist
		})
	if nil != err && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("get dialogs: %w", err)
	}
	if peer.InputPeerClass == nil {
		return nil, ErrPeerNotFound
	}

	_, err = message.
		NewSender(tgClient).
		To(peer.InputPeerClass).
		Clear().
		Background().
		Silent().
		Text(ctx, "Hey! I'm here to upload your Tidal links.")
	if nil != err {
		return nil, fmt.Errorf("send message to peer: %w", err)
	}

	metaCache := newTrackMetaCache()

	return &Uploader{
		storage: storage,
		client:  tgClient,
		pool:    pool,
		close: sync.OnceValue(func() error {
			metaCache.c.Stop()
			return errors.Join(pool.Close(), stop(), storage.Close())
		}),
		conf:      conf,
		peer:      peer,
		logger:    logger,
		metaCache: metaCache,
		docCache:  storage,
	}, nil
}

func (u *Uploader) Close() error {
	if u.close == nil {
		return nil
	}

	if err := u.close(); nil != err {
		return fmt.Errorf("close telegram uploader: %w", err)
	}

	return nil
}

func (u *Uploader) Upload(
	ctx context.Context,
	logger zerolog.Logger,
	dir fs.DownloadsDir,
	link types.Link,
	notifyEmptyVolume func(int) error,
) (err error) {
	if !types.ValidMediaID(link.ID) {
		return errors.New("invalid TIDAL media ID")
	}

	defer func() {
		if nil == err {
			if err := u.peer.ReadHistory(ctx, u.client); nil != err {
				logger.Error().Err(err).Msg("Failed to read peer history")
			}
		}
	}()

	switch link.Kind {
	case types.LinkKindTrack:
		return u.uploadTrack(
			ctx,
			logger,
			dir,
			link.ID,
		)
	case types.LinkKindAlbum:
		return u.uploadAlbum(
			ctx,
			logger,
			dir,
			link.ID,
			notifyEmptyVolume,
		)
	case types.LinkKindPlaylist:
		return u.uploadPlaylist(
			ctx,
			logger,
			dir,
			link.ID,
		)
	case types.LinkKindMix:
		return u.uploadMix(
			ctx,
			logger,
			dir,
			link.ID,
		)
	case types.LinkKindArtistCredits:
		return u.uploadArtistCredits(
			ctx,
			logger,
			dir,
			link.ID,
		)
	case types.LinkKindVideo:
		return errors.New("video links are not supported")
	case types.LinkKindArtist:
		return errors.New("artist links are not supported")
	case types.LinkKindUnknown:
	}

	return fmt.Errorf("unknown link kind: %s", link.Kind)
}

func (u *Uploader) newUploader() *uploader.Uploader {
	return uploader.
		NewUploader(u.pool.Default()).
		WithPartSize(MaxPartSize).
		WithThreads(u.conf.Upload.Threads)
}

func (u *Uploader) uploadAlbum(
	ctx context.Context,
	logger zerolog.Logger,
	dir fs.DownloadsDir,
	id string,
	notifyEmptyVolume func(int) error,
) error {
	if id == "" {
		return nil
	}
	album := dir.Album(id)
	info, err := album.InfoFile.Read()
	if err != nil {
		return fmt.Errorf("read album info: %w", err)
	}
	if len(info.VolumeTrackIDs) == 0 {
		return errors.New("no stream-ready tracks for album")
	}

	var cover tg.InputFileClass
	loadCover := func(ctx context.Context) (tg.InputFileClass, error) {
		if cover != nil {
			return cover, nil
		}
		size, err := uploadFileSize(album.Cover.Path)
		if err != nil {
			return nil, fmt.Errorf("read album cover: %w", err)
		}
		coverProgress := &progress.Cover{Size: size}
		stopTyping := u.startTyping(ctx, progress.NewCoverMonitor(coverProgress), logger)
		defer stopTyping()

		cover, err = u.newUploader().WithProgress(coverProgress).FromPath(ctx, album.Cover.Path)
		if err != nil {
			return nil, fmt.Errorf("upload album cover: %w", err)
		}

		return cover, nil
	}

	for index, trackIDs := range info.VolumeTrackIDs {
		volume := index + 1
		if len(trackIDs) == 0 {
			if err := notifyEmptyVolume(volume); err != nil {
				return fmt.Errorf("report empty album volume %d: %w", volume, err)
			}

			continue
		}
		loadTrack := func(id string) (albumTrack, error) {
			track := album.Track(volume, id)
			size, err := uploadFileSize(track.Path)
			if err != nil {
				return albumTrack{}, err
			}
			metadata, err := track.InfoFile.Read()
			if err != nil {
				return albumTrack{}, fmt.Errorf("read track info: %w", err)
			}
			stored := types.StoredTrack{
				Track:       metadata.Track,
				AlbumTitle:  info.Title,
				ReleaseDate: info.ReleaseDate,
			}
			prepared := storedAlbumTrack(
				id,
				track.Path,
				"",
				&stored,
				&progress.Track{Size: size},
				nil,
			)
			prepared.filename = metadata.UploadFilename()

			return prepared, nil
		}
		if err := u.sendTrackBatches(
			ctx,
			logger,
			trackIDs,
			loadTrack,
			loadCover,
		); err != nil {
			return fmt.Errorf("send album volume %d: %w", volume, err)
		}
	}

	return nil
}

func (u *Uploader) uploadMix(ctx context.Context, logger zerolog.Logger, dir fs.DownloadsDir, id string) error {
	if id == "" {
		return nil
	}
	mix := dir.Mix(id)
	info, err := mix.InfoFile.Read()
	if err != nil {
		return fmt.Errorf("read mix info: %w", err)
	}

	return u.sendStoredCollection(
		ctx,
		logger,
		"mix",
		info.TrackIDs,
		mix.Track,
	)
}

func (u *Uploader) uploadArtistCredits(
	ctx context.Context,
	logger zerolog.Logger,
	dir fs.DownloadsDir,
	id string,
) error {
	credits := dir.ArtistCredits(id)
	info, err := credits.InfoFile.Read()
	if err != nil {
		return fmt.Errorf("read artist credits info: %w", err)
	}

	return u.sendStoredCollection(
		ctx,
		logger,
		"artist credits",
		info.TrackIDs,
		credits.Track,
	)
}

func (u *Uploader) uploadPlaylist(ctx context.Context, logger zerolog.Logger, dir fs.DownloadsDir, id string) error {
	if id == "" {
		return nil
	}
	playlist := dir.Playlist(id)
	info, err := playlist.InfoFile.Read()
	if err != nil {
		return fmt.Errorf("read playlist info: %w", err)
	}

	return u.sendStoredCollection(
		ctx,
		logger,
		"playlist",
		info.TrackIDs,
		playlist.Track,
	)
}

func (u *Uploader) sendStoredCollection(
	ctx context.Context,
	logger zerolog.Logger,
	kind string,
	trackIDs []string,
	trackFile func(string) fs.Track,
) error {
	if len(trackIDs) == 0 {
		return fmt.Errorf("no stream-ready tracks for %s", kind)
	}
	loadTrack := func(id string) (albumTrack, error) {
		track := trackFile(id)
		audioSize, err := uploadFileSize(track.Path)
		if err != nil {
			return albumTrack{}, err
		}
		coverSize, err := uploadFileSize(track.Cover.Path)
		if err != nil {
			return albumTrack{}, err
		}
		info, err := track.InfoFile.Read()
		if err != nil {
			return albumTrack{}, fmt.Errorf("read track info: %w", err)
		}

		return storedAlbumTrack(
			id,
			track.Path,
			track.Cover.Path,
			info,
			&progress.Track{Size: audioSize},
			&progress.Cover{Size: coverSize},
		), nil
	}

	return u.sendTrackBatches(
		ctx,
		logger,
		trackIDs,
		loadTrack,
		nil,
	)
}

func (u *Uploader) sendTrackBatches(
	ctx context.Context,
	logger zerolog.Logger,
	trackIDs []string,
	loadTrack func(string) (albumTrack, error),
	loadCover func(context.Context) (tg.InputFileClass, error),
) error {
	if len(trackIDs) == 0 {
		return nil
	}

	for ids := range slices.Chunk(trackIDs, mathutil.OptimalAlbumSize(len(trackIDs))) {
		if err := ctx.Err(); err != nil {
			return err //nolint:wrapcheck // Preserve the context error for callers.
		}
		tracks := make([]albumTrack, len(ids))
		for i, id := range ids {
			if !types.ValidMediaID(id) {
				return errors.New("invalid stored track ID")
			}
			track, err := loadTrack(id)
			if err != nil {
				return fmt.Errorf("prepare track %s: %w", id, err)
			}
			tracks[i] = track
		}

		var monitor uploadMonitor
		if loadCover != nil {
			album := progress.NewAlbumMonitor(len(tracks))
			for i, track := range tracks {
				album.Set(i, track.trackProgress)
			}
			monitor = album
		} else {
			batch := progress.NewBatchMonitor(len(tracks))
			for i, track := range tracks {
				batch.Set(i, track.trackProgress, track.coverProgress)
			}
			monitor = batch
		}

		if err := u.sendAlbumTracks(
			ctx,
			logger,
			tracks,
			monitor,
			loadCover,
		); err != nil {
			return err
		}
	}

	return nil
}

func uploadFileSize(path string) (int64, error) {
	stat, err := os.Lstat(path)
	if err != nil {
		return 0, fmt.Errorf("stat upload file: %w", err)
	}
	if !stat.Mode().IsRegular() {
		return 0, fmt.Errorf("upload file %q is not a regular file", path)
	}
	if stat.Size() == 0 {
		return 0, fmt.Errorf("upload file %q is empty", path)
	}

	return stat.Size(), nil
}

func (u *Uploader) uploadTrack(ctx context.Context, logger zerolog.Logger, dir fs.DownloadsDir, id string) error {
	// One bot job runs at a time, so this single-track path is not single-flighted.
	service := NewTrackService(
		logger,
		u.metaCache,
		u.docCache,
		downloadsTrackProvider{dir: dir},
		u,
	)

	return service.SendTrack(ctx, u.peer, id)
}

func (u *Uploader) cancelTyping(ctx context.Context) {
	req := &tg.MessagesSetTypingRequest{ //nolint:exhaustruct_v5
		Peer:   u.peer.InputPeerClass,
		Action: &tg.SendMessageCancelAction{},
	}
	ok, err := u.client.MessagesSetTyping(ctx, req)
	if nil != err {
		u.logger.Error().Err(err).Msg("Failed to cancel typing action")

		return
	}
	if !ok {
		u.logger.Error().Msg("Failed to cancel typing action: not ok")
	}
}

func (u *Uploader) sendTyping(ctx context.Context, logger zerolog.Logger, mon uploadMonitor) error {
	percent := mon.Percent()
	logger.Debug().Int("percent", percent).Msg("Sending typing action")

	if percent == 100 {
		return os.ErrProcessDone
	}

	req := &tg.MessagesSetTypingRequest{ //nolint:exhaustruct_v5
		Peer: u.peer.InputPeerClass,
		Action: &tg.SendMessageUploadDocumentAction{
			Progress: percent,
		},
	}
	ok, err := u.client.MessagesSetTyping(ctx, req)
	if nil != err {
		return fmt.Errorf("send typing action: %w", err)
	}
	if !ok {
		return errors.New("send typing action: not ok")
	}

	return nil
}

func (u *Uploader) startTyping(ctx context.Context, mon uploadMonitor, logger zerolog.Logger) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go u.keepTyping(
		ctx,
		mon,
		done,
		logger,
	)

	return func() {
		cancel()
		<-done
	}
}

func (u *Uploader) keepTyping(
	ctx context.Context,
	mon uploadMonitor,
	wait chan<- struct{},
	logger zerolog.Logger,
) {
	defer close(wait)

	ticker := time.NewTicker(1221 * time.Millisecond)
	defer ticker.Stop()
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		u.cancelTyping(cleanupCtx)
	}()

	if err := u.sendTyping(ctx, logger, mon); nil != err {
		if nil == ctx.Err() && !errors.Is(err, os.ErrProcessDone) {
			logger.Error().Err(err).Msg("Failed to send typing action")
			return
		}

		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := u.sendTyping(ctx, logger, mon); nil != err {
				if nil == ctx.Err() && !errors.Is(err, os.ErrProcessDone) {
					logger.Error().Err(err).Msg("Failed to send typing action")
					return
				}

				return
			}
		}
	}
}

func songCaption(
	albumTitle string,
	releaseDate time.Time,
	quality string,
	volumeNumber int,
	trackNumber int,
	trackID string,
	sig string,
) []message.StyledTextOption {
	caption := []message.StyledTextOption{
		styling.Plain("🎵 " + albumTitle),
		styling.Plain("\n"),
		styling.Plain("\n"),
		styling.Plain("📅 " + releaseDate.Format(types.ReleaseDateLayout)),
		styling.Plain("\n"),
		styling.Plain("\n"),
		styling.Plain("📀 Disc " + strconv.Itoa(volumeNumber) + " - Track " + strconv.Itoa(trackNumber)),
		styling.Plain("\n"),
		styling.Plain("\n"),
		styling.Plain("🆔 "),
		styling.Code(trackID),
	}

	if len(quality) > 0 {
		caption = append(
			caption,
			styling.Plain("\n"),
			styling.Plain("\n"),
			styling.Plain("💎 "+quality),
		)
	}

	if len(sig) > 0 {
		caption = append(
			caption,
			styling.Plain("\n"),
			styling.Plain("\n"),
			html.String(nil, sig),
		)
	}

	return caption
}
