package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/joho/godotenv"
	"github.com/rs/zerolog"
	"gopkg.in/yaml.v3"

	"github.com/xeptore/tidalgram/internal/redact"
)

type Config struct {
	Bot      Bot      `yaml:"bot"`
	Log      Log      `yaml:"log"`
	Tidal    Tidal    `yaml:"tidal"`
	Telegram Telegram `yaml:"telegram"`
}

func (c *Config) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Dict("bot", c.Bot.ToDict()).
		Dict("log", c.Log.ToDict()).
		Dict("tidal", c.Tidal.ToDict()).
		Dict("telegram", c.Telegram.ToDict())
}

func (c *Config) setDefaults() {
	c.Bot.setDefaults()
	c.Log.setDefaults()
	c.Tidal.setDefaults()
	c.Telegram.setDefaults()
}

func (c *Config) validate() error {
	if err := c.Bot.validate(); nil != err {
		return fmt.Errorf("bot config validation: %v", err)
	}

	if err := c.Tidal.validate(); nil != err {
		return fmt.Errorf("tidal config validation: %v", err)
	}

	if err := c.Telegram.validate(); nil != err {
		return fmt.Errorf("telegram config validation: %v", err)
	}

	return nil
}

type Bot struct {
	PapaID       int64    `yaml:"papa_id"`
	MamaID       int64    `yaml:"mama_id"`
	APIURL       string   `yaml:"api_url"`
	Token        string   `yaml:"-"`
	CredsDir     string   `yaml:"creds_dir"`
	DownloadsDir string   `yaml:"downloads_dir"`
	Proxy        BotProxy `yaml:"proxy"`
}

func (b *Bot) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Int64("papa_id", b.PapaID).
		Int64("mama_id", b.MamaID).
		Str("api_url", b.APIURL).
		Str("token", redact.String(b.Token)).
		Str("creds_dir", b.CredsDir).
		Str("downloads_dir", b.DownloadsDir).
		Dict("proxy", b.Proxy.ToDict())
}

func (b *Bot) setDefaults() {
	if b.APIURL == "" {
		b.APIURL = "https://api.telegram.org"
	}

	if b.CredsDir == "" {
		b.CredsDir = "./creds"
	}

	if b.DownloadsDir == "" {
		b.DownloadsDir = "./downloads"
	}

	b.Proxy.setDefaults()
}

type BotProxy = SOCKS5Proxy

type SOCKS5Proxy struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

func (bp *SOCKS5Proxy) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Str("host", bp.Host).
		Int("port", bp.Port).
		Str("username", redact.String(bp.Username)).
		Str("password", redact.String(bp.Password))
}

func (bp *SOCKS5Proxy) URL() *url.URL {
	if bp.Host == "" || bp.Port <= 0 {
		return nil
	}

	proxyURL := &url.URL{ //nolint:exhaustruct_v5
		Scheme: "socks5",
		Host:   net.JoinHostPort(bp.Host, strconv.Itoa(bp.Port)),
	}
	if bp.Username != "" || bp.Password != "" {
		proxyURL.User = url.UserPassword(bp.Username, bp.Password)
	}

	return proxyURL
}

func (bp *SOCKS5Proxy) setDefaults() {}

func (bp *SOCKS5Proxy) validate() error {
	if len(bp.Host) > 0 {
		if bp.Port == 0 {
			return errors.New("port is required if host is set")
		}
	}

	if bp.Port != 0 {
		if bp.Port < 0 {
			return errors.New("port must be greater than or equal to 0")
		}

		if bp.Port > 65535 {
			return errors.New("port must be less than or equal to 65535")
		}

		if bp.Host == "" {
			return errors.New("host is required if port is set")
		}
	}

	return nil
}

func (b *Bot) validate() error {
	if b.PapaID == 0 {
		return errors.New("papa_id is required")
	}

	if err := b.validateAPI(); err != nil {
		return err
	}

	credsDir, err := os.Lstat(b.CredsDir)
	if nil != err {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("creds_dir does not exist")
		}

		return fmt.Errorf("stat creds_dir: %v", err)
	}
	if !credsDir.IsDir() {
		return errors.New("creds_dir must be a directory")
	}

	downloadsDir, err := os.Lstat(b.DownloadsDir)
	if nil != err {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("downloads_dir does not exist")
		}

		return fmt.Errorf("stat downloads_dir: %v", err)
	}
	if !downloadsDir.IsDir() {
		return errors.New("downloads_dir must be a directory")
	}

	return nil
}

func (b *Bot) validateAPI() error {
	if b.Token == "" {
		return errors.New("set BOT_TOKEN in the environment or .env file")
	}

	if err := b.Proxy.validate(); nil != err {
		return fmt.Errorf("proxy config validation: %v", err)
	}

	return nil
}

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

func (l *Log) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Str("level", l.Level).
		Str("format", l.Format)
}

func (l *Log) setDefaults() {
	if l.Level == "" {
		l.Level = "info"
	}

	if l.Format == "" {
		l.Format = "pretty"
	}
}

func (l *Log) validate() error {
	if !slices.Contains([]string{"trace", "debug", "info", "warn", "error", "fatal", "panic"}, l.Level) {
		return fmt.Errorf(
			"level must be one of: trace, debug, info, warn, error, fatal, panic, got: %s",
			l.Level,
		)
	}

	if !slices.Contains([]string{"json", "pretty"}, l.Format) {
		return fmt.Errorf("format must be 'json' or 'pretty', got: %s", l.Format)
	}

	return nil
}

type Tidal struct {
	Proxy      SOCKS5Proxy `yaml:"proxy"`
	Downloader Downloader  `yaml:"downloader"`
}

func (t *Tidal) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Dict("proxy", t.Proxy.ToDict()).
		Dict("downloader", t.Downloader.ToDict())
}

func (t *Tidal) setDefaults() {
	t.Downloader.setDefaults()
}

func (t *Tidal) validate() error {
	if err := t.Proxy.validate(); err != nil {
		return fmt.Errorf("proxy config validation: %w", err)
	}

	if err := t.Downloader.validate(); nil != err {
		return fmt.Errorf("downloader config validation: %v", err)
	}

	return nil
}

type Downloader struct {
	Timeouts    DownloadTimeouts    `yaml:"timeouts"`
	Concurrency DownloadConcurrency `yaml:"concurrency"`
}

func (d *Downloader) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Dict("timeouts", d.Timeouts.ToDict()).
		Dict("concurrency", d.Concurrency.ToDict())
}

func (d *Downloader) setDefaults() {
	d.Timeouts.setDefaults()
	d.Concurrency.setDefaults()
}

func (d *Downloader) validate() error {
	if err := d.Timeouts.validate(); nil != err {
		return fmt.Errorf("timeouts config validation: %v", err)
	}

	if err := d.Concurrency.validate(); nil != err {
		return fmt.Errorf("concurrency config validation: %v", err)
	}

	return nil
}

type DownloadTimeouts struct {
	GetTrackCredits     int `yaml:"get_track_credits"`
	GetTrackLyrics      int `yaml:"get_track_lyrics"`
	DownloadCover       int `yaml:"download_cover"`
	GetAlbumInfo        int `yaml:"get_album_info"`
	GetStreamURLs       int `yaml:"get_stream_urls"`
	GetPlaylistInfo     int `yaml:"get_playlist_info"`
	GetMixInfo          int `yaml:"get_mix_info"`
	GetPagedTracks      int `yaml:"get_paged_tracks"`
	DownloadDashSegment int `yaml:"download_dash_segment"`
	GetVNDTrackFileSize int `yaml:"get_vnd_track_file_size"`
	DownloadVNDSegment  int `yaml:"download_vnd_segment"`
}

func (dt *DownloadTimeouts) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Int("get_track_credits", dt.GetTrackCredits).
		Int("get_track_lyrics", dt.GetTrackLyrics).
		Int("download_cover", dt.DownloadCover).
		Int("get_album_info", dt.GetAlbumInfo).
		Int("get_stream_urls", dt.GetStreamURLs).
		Int("get_playlist_info", dt.GetPlaylistInfo).
		Int("get_mix_info", dt.GetMixInfo).
		Int("get_paged_tracks", dt.GetPagedTracks).
		Int("download_dash_segment", dt.DownloadDashSegment).
		Int("get_vnd_track_file_size", dt.GetVNDTrackFileSize).
		Int("download_vnd_segment", dt.DownloadVNDSegment)
}

func (dt *DownloadTimeouts) setDefaults() {
	if dt.GetTrackCredits == 0 {
		dt.GetTrackCredits = 2
	}

	if dt.GetTrackLyrics == 0 {
		dt.GetTrackLyrics = 2
	}

	if dt.DownloadCover == 0 {
		dt.DownloadCover = 10
	}

	if dt.GetAlbumInfo == 0 {
		dt.GetAlbumInfo = 2
	}

	if dt.GetStreamURLs == 0 {
		dt.GetStreamURLs = 2
	}

	if dt.GetPlaylistInfo == 0 {
		dt.GetPlaylistInfo = 2
	}

	if dt.GetMixInfo == 0 {
		dt.GetMixInfo = 2
	}

	if dt.GetPagedTracks == 0 {
		dt.GetPagedTracks = 2
	}

	if dt.DownloadDashSegment == 0 {
		dt.DownloadDashSegment = 60
	}

	if dt.GetVNDTrackFileSize == 0 {
		dt.GetVNDTrackFileSize = 5
	}

	if dt.DownloadVNDSegment == 0 {
		dt.DownloadVNDSegment = 60
	}
}

func (dt *DownloadTimeouts) validate() error {
	if dt.GetTrackCredits < 0 {
		return errors.New("get_track_credits must be greater than 0")
	}

	if dt.GetTrackLyrics < 0 {
		return errors.New("get_track_lyrics must be greater than 0")
	}

	if dt.DownloadCover < 0 {
		return errors.New("download_cover must be greater than 0")
	}

	if dt.GetAlbumInfo < 0 {
		return errors.New("get_album_info must be greater than 0")
	}

	if dt.GetStreamURLs < 0 {
		return errors.New("get_stream_urls must be greater than 0")
	}

	if dt.GetPlaylistInfo < 0 {
		return errors.New("get_playlist_info must be greater than 0")
	}

	if dt.GetMixInfo < 0 {
		return errors.New("get_mix_info must be greater than 0")
	}

	if dt.GetPagedTracks < 0 {
		return errors.New("get_page_tracks must be greater than 0")
	}

	if dt.DownloadDashSegment < 0 {
		return errors.New("download_dash_segment must be greater than 0")
	}

	if dt.GetVNDTrackFileSize < 0 {
		return errors.New("get_vnd_track_file_size must be greater than 0")
	}

	if dt.DownloadVNDSegment < 0 {
		return errors.New("download_vnd_segment must be greater than 0")
	}

	return nil
}

type DownloadConcurrency struct {
	AlbumTracks         int `yaml:"album_tracks"`
	PlaylistTracks      int `yaml:"playlist_tracks"`
	MixTracks           int `yaml:"mix_tracks"`
	ArtistCreditsTracks int `yaml:"artist_credits_tracks"`
	VNDTrackParts       int `yaml:"vnd_track_parts"`
}

func (dc *DownloadConcurrency) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Int("album_tracks", dc.AlbumTracks).
		Int("playlist_tracks", dc.PlaylistTracks).
		Int("mix_tracks", dc.MixTracks).
		Int("artist_credits_tracks", dc.ArtistCreditsTracks).
		Int("vnd_track_parts", dc.VNDTrackParts)
}

func (dc *DownloadConcurrency) setDefaults() {
	if dc.AlbumTracks == 0 {
		dc.AlbumTracks = 7
	}

	if dc.PlaylistTracks == 0 {
		dc.PlaylistTracks = 7
	}

	if dc.MixTracks == 0 {
		dc.MixTracks = 7
	}

	if dc.ArtistCreditsTracks == 0 {
		dc.ArtistCreditsTracks = 7
	}

	if dc.VNDTrackParts == 0 {
		dc.VNDTrackParts = 5
	}
}

func (dc *DownloadConcurrency) validate() error {
	if dc.AlbumTracks < 0 {
		return errors.New("album_tracks must be greater than 0")
	}

	if dc.PlaylistTracks < 0 {
		return errors.New("playlist_tracks must be greater than 0")
	}

	if dc.MixTracks < 0 {
		return errors.New("mix_tracks must be greater than 0")
	}

	if dc.ArtistCreditsTracks < 0 {
		return errors.New("artist_credits_tracks must be greater than 0")
	}

	if dc.VNDTrackParts < 0 {
		return errors.New("vnd_track_parts must be greater than 0")
	}

	return nil
}

type Telegram struct {
	AppID   int          `yaml:"app_id"`
	AppHash string       `yaml:"app_hash"`
	Storage Storage      `yaml:"storage"`
	Proxy   SessionProxy `yaml:"proxy"`
	Upload  Upload       `yaml:"upload"`
}

func (tg *Telegram) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Int("app_id", tg.AppID).
		Str("app_hash", redact.String(tg.AppHash)).
		Dict("storage", tg.Storage.ToDict()).
		Dict("proxy", tg.Proxy.ToDict()).
		Dict("upload", tg.Upload.ToDict())
}

func (tg *Telegram) setDefaults() {
	tg.Storage.setDefaults()
	tg.Proxy.setDefaults()
	tg.Upload.setDefaults()
}

func (tg *Telegram) validate() error {
	if err := tg.validateSession(); err != nil {
		return err
	}

	if err := tg.Upload.validate(); err != nil {
		return fmt.Errorf("upload config validation: %w", err)
	}

	return nil
}

func (tg *Telegram) validateSession() error {
	if tg.AppID == 0 {
		return errors.New("app_id is required")
	}

	if tg.AppHash == "" {
		return errors.New("app_hash is required")
	}

	if err := tg.Storage.validate(); nil != err {
		return fmt.Errorf("storage config validation: %v", err)
	}

	if err := tg.Proxy.validate(); nil != err {
		return fmt.Errorf("proxy config validation: %v", err)
	}

	return nil
}

type Storage struct {
	Path string `yaml:"path"`
}

func (s *Storage) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Str("path", s.Path)
}

func (s *Storage) setDefaults() {
	if s.Path == "" {
		s.Path = "./telegram.db"
	}
}

func (s *Storage) validate() error {
	return nil
}

type SessionProxy struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

func (tp *SessionProxy) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Str("host", tp.Host).
		Int("port", tp.Port).
		Str("username", redact.String(tp.Username)).
		Str("password", redact.String(tp.Password))
}

func (tp *SessionProxy) setDefaults() {}

func (tp *SessionProxy) validate() error {
	if len(tp.Host) > 0 {
		if tp.Port == 0 {
			return errors.New("port is required if host is set")
		}

		if tp.Port < 0 {
			return errors.New("port must be greater than or equal to 0")
		}
	}

	if tp.Port != 0 {
		if tp.Port < 0 {
			return errors.New("port must be greater than or equal to 0")
		}

		if tp.Port > 65535 {
			return errors.New("port must be less than or equal to 65535")
		}

		if tp.Host == "" {
			return errors.New("host is required if port is set")
		}
	}

	return nil
}

type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); nil != err {
		return fmt.Errorf("parse duration: %v", err)
	}

	parsed, err := time.ParseDuration(s)
	if nil != err {
		return fmt.Errorf("parse duration: %v", err)
	}

	d.Duration = parsed

	return nil
}

type Upload struct {
	Threads       int        `yaml:"threads"`
	PoolSize      int        `yaml:"pool_size"`
	Limit         int        `yaml:"limit"`
	Signature     string     `yaml:"signature"`
	Peer          UploadPeer `yaml:"peer"`
	PauseDuration Duration   `yaml:"pause_duration"`
}

func (u *Upload) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Int("threads", u.Threads).
		Int("pool_size", u.PoolSize).
		Int("limit", u.Limit).
		Str("signature", u.Signature).
		Dict("peer", u.Peer.ToDict()).
		Dur("pause_duration", u.PauseDuration.Duration)
}

func (u *Upload) setDefaults() {
	if u.Threads == 0 {
		u.Threads = 8
	}

	if u.PoolSize == 0 {
		u.PoolSize = 8
	}

	if u.Limit == 0 {
		u.Limit = 4
	}

	if u.PauseDuration.Duration == 0 {
		u.PauseDuration.Duration = 1500 * time.Millisecond
	}

	u.Peer.setDefaults()
}

func (u *Upload) validate() error {
	if u.Threads < 0 {
		return errors.New("threads must be greater than 0")
	}

	if u.PoolSize < 0 {
		return errors.New("pool_size must be greater than 0")
	}

	if u.Limit < 0 {
		return errors.New("limit must be greater than 0")
	}

	if u.PauseDuration.Duration < 0 {
		return errors.New("pause_duration must be greater than 0")
	}

	if err := u.Peer.validate(); nil != err {
		return fmt.Errorf("peer config validation: %v", err)
	}

	return nil
}

type UploadPeer struct {
	ID   int64  `yaml:"id"`
	Kind string `yaml:"kind"`
}

func (p *UploadPeer) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Int64("id", p.ID).
		Str("kind", p.Kind)
}

func (p *UploadPeer) setDefaults() {}

func (p *UploadPeer) validate() error {
	if p.ID == 0 {
		return errors.New("id is required")
	}

	if p.Kind == "" {
		return errors.New("kind is required")
	}
	if !slices.Contains([]string{"user", "chat", "channel"}, p.Kind) {
		return fmt.Errorf("invalid peer kind: %s. must be one of: user, chat, channel", p.Kind)
	}

	return nil
}

const defaultFilename = "config.yaml"

func Load(filename string) (*Config, error) {
	return load(filename, true, (*Config).validate)
}

func LoadTelegram(filename string) (*Config, error) {
	return load(filename, false, func(conf *Config) error {
		if err := conf.Telegram.validateSession(); err != nil {
			return fmt.Errorf("telegram config validation: %w", err)
		}

		return nil
	})
}

func LoadBotAPI(filename string) (*Config, error) {
	return load(filename, true, func(conf *Config) error {
		if err := conf.Bot.validateAPI(); err != nil {
			return fmt.Errorf("bot config validation: %w", err)
		}

		return nil
	})
}

func load(filename string, needsBotToken bool, validate func(*Config) error) (*Config, error) {
	useDefault := filename == ""
	if useDefault {
		filename = defaultFilename
	}

	data, err := os.ReadFile(filename)
	missingDefault := useDefault && errors.Is(err, os.ErrNotExist)
	if err != nil && !missingDefault {
		return nil, fmt.Errorf("read config file %q: %w", filename, err)
	}

	var conf Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&conf); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse config file %q: %w", filename, err)
	}

	if needsBotToken {
		token, ok := os.LookupEnv("BOT_TOKEN")
		if !ok {
			env, err := godotenv.Read()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("load .env file: %w", err)
			}
			token = env["BOT_TOKEN"]
		}
		conf.Bot.Token = token
	}

	conf.setDefaults()
	if err := conf.Log.validate(); err != nil {
		return nil, fmt.Errorf("log config validation: %w", err)
	}
	if err := validate(&conf); err != nil {
		return nil, fmt.Errorf("validate config %q: %w", filename, err)
	}

	return &conf, nil
}
