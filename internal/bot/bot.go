package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers/filters/message"
	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/buildinfo"
	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/telegram"
	"github.com/xeptore/tidalgram/internal/tidal"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

var ErrChatNotFound = errors.New("bot: chat not found")

const (
	LongPollTimeout        = 30
	LongPollRequestTimeout = 40 * time.Second
	botNotificationTimeout = 10 * time.Second
)

type Bot struct {
	bot        *gotgbot.Bot
	updater    *ext.Updater
	dispatcher *ext.Dispatcher
	logger     zerolog.Logger
	papaChatID int64
	mamaChatID int64
	Account    Account
}

type Account struct {
	ID        int64
	Username  string
	IsBot     bool
	IsPremium bool
	FirstName string
	LastName  string
}

func (a *Account) ToDict() *zerolog.Event {
	return zerolog.
		Dict().
		Int64("id", a.ID).
		Str("username", a.Username).
		Bool("is_bot", a.IsBot).
		Bool("is_premium", a.IsPremium).
		Str("first_name", a.FirstName).
		Str("last_name", a.LastName)
}

func New(ctx context.Context, logger zerolog.Logger, conf config.Bot) (*Bot, error) {
	b, err := newAuthenticatedBot(ctx, conf.Token, &gotgbot.BaseBotClient{
		Client:             NewHTTPClient(http.ProxyURL(conf.Proxy.URL())),
		UseTestEnvironment: false,
		DefaultRequestOpts: &gotgbot.RequestOpts{
			Timeout:        10 * time.Minute,
			APIURL:         conf.APIURL,
			OverrideParams: nil,
		},
	})
	if nil != err {
		return nil, fmt.Errorf("create bot: %w", err)
	}

	dispatcher := ext.NewDispatcher(&ext.DispatcherOpts{ //nolint:exhaustruct_v5
		Error: func(_ *gotgbot.Bot, _ *ext.Context, err error) ext.DispatcherAction {
			if errors.Is(ctx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
				logger.Warn().Msg("Context cancelled while handling update")
				return ext.DispatcherActionEndGroups
			}

			logger.Error().Err(err).Msg("An error occurred while handling update")

			return ext.DispatcherActionNoop
		},
		Panic: func(_ *gotgbot.Bot, _ *ext.Context, r any) {
			logger.Error().Any("panic", r).Bytes("panic_stack", debug.Stack()).Msg("Panic occurred while handling update")
		},
		MaxRoutines: 10,
	})
	updater := ext.NewUpdater(newJoiningDispatcher(dispatcher.Start, dispatcher.Stop), nil)

	return &Bot{
		bot:        b,
		updater:    updater,
		dispatcher: dispatcher,
		logger:     logger,
		papaChatID: conf.PapaID,
		mamaChatID: conf.MamaID,
		Account:    fillAccount(b),
	}, nil
}

// joiningDispatcher waits for the update reader to finish registering work before
// Dispatcher.Stop waits for handlers. The updater closes updates before calling Stop.
type joiningDispatcher[Update any] struct {
	start func(*gotgbot.Bot, <-chan Update)
	stop  func()
	done  chan struct{}
}

func newJoiningDispatcher[Update any](start func(*gotgbot.Bot, <-chan Update), stop func()) *joiningDispatcher[Update] {
	return &joiningDispatcher[Update]{
		start: start,
		stop:  stop,
		done:  make(chan struct{}),
	}
}

func (d *joiningDispatcher[Update]) Start(b *gotgbot.Bot, updates <-chan Update) {
	defer close(d.done)
	d.start(b, updates)
}

func (d *joiningDispatcher[Update]) Stop() {
	<-d.done
	d.stop()
}

func fillAccount(b *gotgbot.Bot) Account {
	return Account{
		ID:        b.Id,
		Username:  b.Username,
		IsBot:     b.IsBot,
		IsPremium: b.IsPremium,
		FirstName: b.FirstName,
		LastName:  b.LastName,
	}
}

func NewHTTPClient(proxy func(*http.Request) (*url.URL, error)) http.Client {
	return http.Client{ //nolint:exhaustruct_v5
		Transport:     httputil.NewTransport(proxy),
		CheckRedirect: httputil.StopRedirect,
	}
}

func (b *Bot) Start(ctx context.Context) error {
	pollOpts := ext.PollingOpts{
		DropPendingUpdates: false,
		GetUpdatesOpts: &gotgbot.GetUpdatesOpts{ //nolint:exhaustruct_v5
			Timeout: LongPollTimeout,
			RequestOpts: &gotgbot.RequestOpts{ //nolint:exhaustruct_v5
				Timeout: LongPollRequestTimeout,
			},
			AllowedUpdates: []string{"message"},
		},
		EnableWebhookDeletion: false,
	}

	sendOpts := &gotgbot.SendMessageOpts{ //nolint:exhaustruct_v5
		ParseMode: gotgbot.ParseModeMarkdownV2,
	}
	compiledAt, err := time.Parse(time.RFC3339, buildinfo.CompileTime)
	compileTime := "unknown"
	if err != nil {
		b.logger.Warn().Err(err).Msg("invalid build timestamp")
	} else {
		compileTime = compiledAt.UTC().Format("2006/01/02 15:04:05") + " UTC"
	}
	versionInfo := strings.Join(
		[]string{
			"> 🏷️ Version: `" + buildinfo.Version + "`",
			"> 🕒 Compiled At: `" + compileTime + "`",
		},
		"\n",
	)
	if _, err := b.bot.SendMessageWithContext(
		ctx,
		b.papaChatID,
		"I'm online, papa 🙂\n\n"+versionInfo,
		sendOpts,
	); err != nil {
		return fmt.Errorf("send message: %w", err)
	}

	if b.mamaChatID != 0 {
		msg := "I'm online, mama 🙂\n\n" + versionInfo
		if _, err := b.bot.SendMessageWithContext(
			ctx,
			b.mamaChatID,
			msg,
			sendOpts,
		); err != nil {
			return fmt.Errorf("send message: %w", err)
		}
	}

	if _, err := b.bot.DeleteMyCommandsWithContext(ctx, nil); nil != err {
		return fmt.Errorf("delete bot commands: %w", err)
	}

	commands := []gotgbot.BotCommand{
		{
			Command:     "/hello",
			Description: "Says hello to the bot.",
			IsEphemeral: false,
		},
		{
			Command:     "/cancel",
			Description: "Cancels the running download job if any.",
			IsEphemeral: false,
		},
		{
			Command:     "/tidal_login",
			Description: "Starts Tidal authorization flow.",
			IsEphemeral: false,
		},
		{
			Command:     "/tidal_auth_status",
			Description: "Pings Tidal and reports authentication state.",
			IsEphemeral: false,
		},
	}
	if _, err := b.bot.SetMyCommandsWithContext(ctx, commands, nil); nil != err {
		return fmt.Errorf("set bot commands: %w", err)
	}

	// The updater owns polling cancellation. Perform its startup request with the caller's context.
	webhookOpts := &gotgbot.DeleteWebhookOpts{DropPendingUpdates: true} //nolint:exhaustruct_v5
	if _, err := b.bot.DeleteWebhookWithContext(ctx, webhookOpts); nil != err {
		return fmt.Errorf("delete webhook before polling: %w", err)
	}
	if err := ctx.Err(); nil != err {
		return fmt.Errorf("start polling: %w", err)
	}

	if err := b.updater.StartPolling(b.bot, &pollOpts); nil != err {
		return fmt.Errorf("start polling: %w", err)
	}

	return nil
}

func (b *Bot) Stop(ctx context.Context) error {
	if err := b.updater.Stop(); nil != err {
		return fmt.Errorf("bot stop updater: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), botNotificationTimeout)
	defer cancel()

	sendOpts := &gotgbot.SendMessageOpts{ //nolint:exhaustruct_v5
		ParseMode: gotgbot.ParseModeMarkdown,
	}
	if _, err := b.bot.SendMessageWithContext(ctx, b.papaChatID, "I'm going offline, papa 💤", sendOpts); nil != err {
		return fmt.Errorf("send message: %w", err)
	}

	if b.mamaChatID != 0 {
		if _, err := b.bot.SendMessageWithContext(ctx, b.mamaChatID, "I'm going offline, mama 💤", sendOpts); nil != err {
			return fmt.Errorf("send message: %w", err)
		}
	}

	return nil
}

type API struct {
	bot     *gotgbot.Bot
	Account Account
}

func NewAPI(ctx context.Context, logger zerolog.Logger, conf config.Bot) (*API, error) {
	b, err := newAuthenticatedBot(ctx, conf.Token, &gotgbot.BaseBotClient{ //nolint:exhaustruct_v5
		Client: NewHTTPClient(http.ProxyURL(conf.Proxy.URL())),
	})
	if nil != err {
		return nil, fmt.Errorf("create bot: %w", err)
	}

	return &API{
		bot:     b,
		Account: fillAccount(b),
	}, nil
}

func newAuthenticatedBot(ctx context.Context, token string, client gotgbot.BotClient) (*gotgbot.Bot, error) {
	b := &gotgbot.Bot{Token: token, BotClient: client} //nolint:exhaustruct_v5 // GetMe fills in the user.
	user, err := b.GetMeWithContext(ctx, &gotgbot.GetMeOpts{
		RequestOpts: &gotgbot.RequestOpts{Timeout: 10 * time.Second}, //nolint:exhaustruct_v5
	})
	if nil != err {
		return nil, fmt.Errorf("check bot token: %w", err)
	}
	b.User = *user

	return b, nil
}

// Logout logs out from the cloud Bot API server before launching the bot locally.
// You must log out the bot before running it locally,
// otherwise there is no guarantee that the bot will receive updates.
// After a successful call, you can immediately log in on a local server,
// but will not be able to log in back to the cloud Bot API server for 10 minutes.
func (api *API) Logout(ctx context.Context) error {
	if _, err := api.bot.LogOutWithContext(ctx, nil); nil != err {
		return fmt.Errorf("log out: %w", err)
	}

	return nil
}

// Close closes the bot instance before moving it from one local server to another.
// The method will return error 429 in the first 10 minutes after the bot is launched.
func (api *API) Close(ctx context.Context) error {
	if _, err := api.bot.DeleteWebhookWithContext(ctx, nil); nil != err {
		return fmt.Errorf("delete webhook: %w", err)
	}

	if _, err := api.bot.CloseWithContext(ctx, nil); nil != err {
		return fmt.Errorf("close bot: %w", err)
	}

	return nil
}

func (b *Bot) RegisterHandlers(
	ctx context.Context,
	logger zerolog.Logger,
	conf config.Bot,
	td *tidal.Client,
	up *telegram.Uploader,
	worker *Worker,
) {
	b.dispatcher.AddHandler(
		handlers.
			NewMessage(
				tidalURLFilter,
				NewChainHandler(
					NewPapaOrMamaOnlyGuard(conf.PapaID, conf.MamaID),
					NewTidalURLHandler(
						ctx,
						logger,
						td,
						conf,
						up,
						worker,
					),
				),
			).
			SetAllowChannel(false).
			SetAllowEdited(false),
	)

	b.dispatcher.AddHandler(
		handlers.
			NewCommand(
				"hello",
				NewChainHandler(
					NewHelloCommandHandler(ctx, conf.PapaID, conf.MamaID),
				),
			).
			SetAllowChannel(false).
			SetAllowEdited(false),
	)

	b.dispatcher.AddHandler(
		handlers.
			NewCommand(
				"cancel",
				NewChainHandler(
					NewPapaOrMamaOnlyGuard(conf.PapaID, conf.MamaID),
					NewCancelCommandHandler(ctx, worker),
				),
			).
			SetAllowChannel(false).
			SetAllowEdited(false),
	)

	b.dispatcher.AddHandler(
		handlers.
			NewCommand(
				tidalLoginCommand,
				NewChainHandler(
					NewPapaOrMamaOnlyGuard(conf.PapaID, conf.MamaID),
					NewTidalLoginCommandHandler(ctx, logger, td),
				),
			).
			SetAllowChannel(false).
			SetAllowEdited(false),
	)

	b.dispatcher.AddHandler(
		handlers.
			NewCommand(
				"tidal_auth_status",
				NewChainHandler(
					NewPapaOrMamaOnlyGuard(conf.PapaID, conf.MamaID),
					NewTidalAuthStatusCommandHandler(ctx, td),
				),
			).
			SetAllowChannel(false).
			SetAllowEdited(false),
	)
}

func tidalURLFilter(msg *gotgbot.Message) bool {
	if !message.Text(msg) || message.Command(msg) {
		return false
	}

	for msgURL := range messageURLs(msg) {
		if IsTidalURL(msgURL) {
			return true
		}
	}

	return false
}

func IsTidalURL(msg string) bool {
	u, err := url.Parse(msg)
	if nil != err {
		return false
	}

	if u.Scheme != "https" || u.User != nil {
		return false
	}

	switch u.Host {
	case "tidal.com", "www.tidal.com", "listen.tidal.com":
	default:
		return false
	}

	pathParts := tidal.NormalizePathParts(u.Path)
	if len(pathParts) != 2 || !types.ValidMediaID(pathParts[1]) {
		return false
	}
	// A trailing "u" marks a shared link and requires an ID before it.
	if len(pathParts) == 2 && pathParts[1] == "u" {
		return false
	}

	switch pathParts[0] {
	case "mix", "playlist", "album", "artist", "credits", "track", "video":
	default:
		return false
	}

	return true
}

type messageLink struct {
	types.Link

	text   string
	entity gotgbot.MessageEntity
}

func extractMessageLinks(msg *gotgbot.Message) []messageLink {
	out := make([]messageLink, 0, len(msg.Entities))

	for msgURL, entity := range messageURLs(msg) {
		if !IsTidalURL(msgURL) {
			continue
		}

		link, err := tidal.ParseLink(msgURL)
		if err != nil {
			continue
		}
		out = append(out, messageLink{Link: link, text: msgURL, entity: entity})
	}

	return slices.Clip(out)
}

func messageURLs(msg *gotgbot.Message) func(yield func(string, gotgbot.MessageEntity) bool) {
	return func(yield func(string, gotgbot.MessageEntity) bool) {
		text := utf16.Encode([]rune(msg.Text))
		size := int64(len(text))
		for _, ent := range msg.Entities {
			if ent.Type != "url" || ent.Offset < 0 || ent.Offset > size ||
				ent.Length <= 0 || ent.Length > size-ent.Offset {
				continue
			}

			if !yield(string(utf16.Decode(text[ent.Offset:ent.Offset+ent.Length])), ent) {
				return
			}
		}
	}
}

func (link messageLink) replyParameters(msg *gotgbot.Message) *gotgbot.ReplyParameters {
	reply := &gotgbot.ReplyParameters{MessageId: msg.MessageId} //nolint:exhaustruct_v5
	// Telegram limits quotes to 1024 characters.
	if utf8.RuneCountInString(link.text) > 1024 {
		return reply
	}

	reply.Quote = link.text
	reply.QuotePosition = link.entity.Offset
	start := link.entity.Offset
	end := start + link.entity.Length
	for _, entity := range msg.Entities {
		switch entity.Type {
		case "bold", "italic", "underline", "strikethrough", "spoiler", "custom_emoji", "date_time":
		default:
			continue
		}

		overlapStart := max(start, entity.Offset)
		overlapEnd := min(end, entity.Offset+entity.Length)
		if overlapStart >= overlapEnd {
			continue
		}

		entity.Offset = overlapStart - start
		entity.Length = overlapEnd - overlapStart
		reply.QuoteEntities = append(reply.QuoteEntities, entity)
	}

	return reply
}
