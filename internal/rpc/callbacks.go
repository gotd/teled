package rpc

import (
	"bytes"
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/go-faster/errors"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

// botCallbackTimeout is how long messages.getBotCallbackAnswer waits for the
// bot to answer before failing with BOT_RESPONSE_TIMEOUT.
const botCallbackTimeout = 10 * time.Second

// encodeMarkup TL-encodes a bot keyboard for storage; nil encodes to nil.
func encodeMarkup(m tg.ReplyMarkupClass) ([]byte, error) {
	if m == nil {
		return nil, nil
	}

	var b bin.Buffer
	if err := m.Encode(&b); err != nil {
		return nil, errors.Wrap(err, "encode reply markup")
	}

	return b.Raw(), nil
}

// decodeMarkup is the inverse of encodeMarkup. Stored data that does not
// decode yields no keyboard.
func decodeMarkup(data []byte) tg.ReplyMarkupClass {
	if len(data) == 0 {
		return nil
	}

	m, err := tg.DecodeReplyMarkup(&bin.Buffer{Buf: data})
	if err != nil {
		return nil
	}

	return m
}

// botMarkup returns the keyboard to store for a message sent by caller:
// Telegram ignores reply_markup from users.
func botMarkup(caller teled.User, m tg.ReplyMarkupClass) ([]byte, error) {
	if !caller.IsBot {
		return nil, nil
	}

	data, err := encodeMarkup(m)
	if err != nil {
		return nil, tgerr.New(400, "REPLY_MARKUP_INVALID")
	}

	return data, nil
}

// hasCallbackButton reports whether an inline keyboard has a callback button
// with data.
func hasCallbackButton(m tg.ReplyMarkupClass, data []byte) bool {
	inline, ok := m.(*tg.ReplyInlineMarkup)
	if !ok {
		return false
	}

	for _, row := range inline.Rows {
		for _, b := range row.Buttons {
			if t, ok := b.Type.(*tg.InlineButtonTypeCallback); ok && bytes.Equal(t.Data, data) {
				return true
			}
		}
	}

	return false
}

// chatInstance identifies the private chat of two users, the same for both,
// as updateBotCallbackQuery.chat_instance does.
func chatInstance(a, b int64) int64 {
	if a > b {
		a, b = b, a
	}

	return a*1_000_003 ^ b
}

// pendingCallback is a callback query waiting for the bot's answer.
type pendingCallback struct {
	botID  int64
	answer chan *tg.MessagesBotCallbackAnswer
}

// callbackRegistry tracks callback queries sent to bots and not answered yet.
// Queries live only in memory: a query dies with the request waiting for it.
type callbackRegistry struct {
	mu      sync.Mutex
	pending map[int64]*pendingCallback
}

func newCallbackRegistry() *callbackRegistry {
	return &callbackRegistry{pending: map[int64]*pendingCallback{}}
}

// add registers a query to botID and returns its id.
func (r *callbackRegistry) add(botID int64) (int64, *pendingCallback) {
	r.mu.Lock()
	defer r.mu.Unlock()

	p := &pendingCallback{botID: botID, answer: make(chan *tg.MessagesBotCallbackAnswer, 1)}

	for {
		id := rand.Int64() //nolint:gosec // query ids need not be secret
		if _, ok := r.pending[id]; id != 0 && !ok {
			r.pending[id] = p

			return id, p
		}
	}
}

// remove forgets a query.
func (r *callbackRegistry) remove(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.pending, id)
}

// answer delivers botID's answer to query id; false when there is no such
// query for the bot.
func (r *callbackRegistry) answer(botID, id int64, a *tg.MessagesBotCallbackAnswer) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	p, ok := r.pending[id]
	if !ok || p.botID != botID {
		return false
	}

	delete(r.pending, id)

	p.answer <- a

	return true
}

// messagesGetBotCallbackAnswer presses a callback button: the bot gets
// updateBotCallbackQuery and the caller waits for messages.setBotCallbackAnswer.
func (h *Handler) messagesGetBotCallbackAnswer(
	ctx context.Context, req *tg.MessagesGetBotCallbackAnswerRequest,
) (*tg.MessagesBotCallbackAnswer, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	bot, err := h.resolvePeerUser(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if !bot.IsBot {
		return nil, tgerr.New(400, "BOT_INVALID")
	}

	m, ok, err := h.db.MessageByLocal(ctx, caller.ID, int64(req.MsgID))
	if err != nil {
		return nil, h.internal(ctx, "callback message", err)
	}

	if !ok || m.PeerUserID != bot.ID || m.Out {
		return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
	}

	if !hasCallbackButton(decodeMarkup(m.ReplyMarkup), req.Data) {
		return nil, tgerr.New(400, "DATA_INVALID")
	}

	botView, ok, err := h.db.MessageByGlobal(ctx, bot.ID, m.GlobalID)
	if err != nil {
		return nil, h.internal(ctx, "bot message", err)
	}

	// Nobody would answer: fail now rather than after the timeout.
	if !ok || len(h.sessions.get(bot.ID)) == 0 {
		return nil, tgerr.New(400, "BOT_RESPONSE_TIMEOUT")
	}

	id, p := h.callbacks.add(bot.ID)
	defer h.callbacks.remove(id)

	h.push(ctx, bot.ID,
		[]tg.UserClass{h.tgUser(caller, false), h.tgUser(bot, true)},
		int(time.Now().Unix()),
		&tg.UpdateBotCallbackQuery{
			QueryID:      id,
			UserID:       caller.ID,
			Peer:         &tg.PeerUser{UserID: caller.ID},
			MsgID:        int(botView.LocalID),
			ChatInstance: chatInstance(caller.ID, bot.ID),
			Data:         req.Data,
		},
	)

	timer := time.NewTimer(botCallbackTimeout)
	defer timer.Stop()

	select {
	case a := <-p.answer:
		return a, nil
	case <-timer.C:
		return nil, tgerr.New(400, "BOT_RESPONSE_TIMEOUT")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// messagesSetBotCallbackAnswer is the bot's answer to a callback query.
func (h *Handler) messagesSetBotCallbackAnswer(ctx context.Context, req *tg.MessagesSetBotCallbackAnswerRequest) (bool, error) {
	bot, err := h.requireBot(ctx)
	if err != nil {
		return false, err
	}

	a := &tg.MessagesBotCallbackAnswer{
		Alert:     req.Alert,
		Message:   req.Message,
		HasURL:    req.URL != "",
		URL:       req.URL,
		CacheTime: req.CacheTime,
	}
	a.SetFlags()

	if !h.callbacks.answer(bot.ID, req.QueryID, a) {
		return false, tgerr.New(400, "QUERY_ID_INVALID")
	}

	return true, nil
}

// botInfo is the bot_info of users.getFullUser for a bot: its default
// commands.
func (h *Handler) botInfo(ctx context.Context, bot teled.User) (tg.BotInfo, error) {
	commands, err := h.db.BotCommands(ctx, bot.ID, scopeKey(nil), "")
	if err != nil {
		return tg.BotInfo{}, err
	}

	info := tg.BotInfo{UserID: bot.ID, Description: bot.About}
	for _, c := range commands {
		info.Commands = append(info.Commands, tg.BotCommand{Command: c.Command, Description: c.Description})
	}

	info.SetFlags()

	return info, nil
}
