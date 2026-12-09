package teledtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/session"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled/teledtest"
)

// botChat signs up Biba and logs in a bot with commands, returning their
// sessions and users.
func botChat(ctx context.Context, t *testing.T, srv *teledtest.Server) (user, bot *session.StorageMemory, biba, botUser *tg.User) {
	t.Helper()

	user, bot = &session.StorageMemory{}, &session.StorageMemory{}

	var err error

	biba, err = srv.SignUp(ctx, user, "+15550003333", "Биба")
	require.NoError(t, err)

	require.NoError(t, srv.Run(ctx, bot, func(api *tg.Client) error {
		auth, err := api.AuthImportBotAuthorization(ctx, &tg.AuthImportBotAuthorizationRequest{
			APIID: 1, APIHash: "hash", BotAuthToken: "777:secret",
		})
		if err != nil {
			return err
		}

		botUser = auth.(*tg.AuthAuthorization).User.(*tg.User)

		_, err = api.BotsSetBotCommands(ctx, &tg.BotsSetBotCommandsRequest{
			Scope: &tg.BotCommandScopeDefault{},
			Commands: []tg.BotCommand{
				{Command: "start", Description: "Start"},
				{Command: "menu", Description: "Show the menu"},
			},
		})

		return err
	}))

	return user, bot, biba, botUser
}

// menu is an inline keyboard with a callback button and a URL button.
func menu(data string) *tg.ReplyInlineMarkup {
	return &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{
		Buttons: []tg.KeyboardInlineButton{
			{Text: "Press", Type: &tg.InlineButtonTypeCallback{Data: []byte(data)}},
			{Text: "Site", Type: &tg.InlineButtonTypeURL{URL: "https://example.com"}},
		},
	}}}
}

func TestBotKeyboardAndCallback(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		user, bot, biba, botUser := botChat(ctx, t, srv)

		// Biba's markup is ignored: users cannot attach keyboards.
		require.NoError(t, srv.Run(ctx, user, func(api *tg.Client) error {
			full, err := api.UsersGetFullUser(ctx, &tg.InputUser{UserID: botUser.ID, AccessHash: botUser.AccessHash})
			require.NoError(t, err)

			info, ok := full.FullUser.GetBotInfo()
			require.True(t, ok, "bot_info")
			require.Equal(t, botUser.ID, info.UserID)
			require.Equal(t, []tg.BotCommand{
				{Command: "start", Description: "Start"},
				{Command: "menu", Description: "Show the menu"},
			}, info.Commands)

			_, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputUser(botUser), Message: "/start", RandomID: 1, ReplyMarkup: menu("x"),
			})
			require.NoError(t, err)

			_, ok = last(ctx, t, api, inputUser(botUser)).GetReplyMarkup()
			require.False(t, ok, "user markup stored")

			return nil
		}))

		updates := listen(ctx, t, srv, bot)

		require.NoError(t, srv.Run(ctx, bot, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputUser(biba), Message: "Menu", RandomID: 2, ReplyMarkup: menu("ok"),
			})

			return err
		}))

		require.NoError(t, srv.Run(ctx, user, func(api *tg.Client) error {
			msg := last(ctx, t, api, inputUser(botUser))
			require.Equal(t, "Menu", msg.Message)
			require.Equal(t, 2, msg.ID)

			markup, ok := msg.GetReplyMarkup()
			require.True(t, ok, "reply_markup")
			require.Equal(t, menu("ok"), markup)

			// Only the keyboard's own callback data is accepted.
			_, err := api.MessagesGetBotCallbackAnswer(ctx, &tg.MessagesGetBotCallbackAnswerRequest{
				Peer: inputUser(botUser), MsgID: msg.ID, Data: []byte("nope"),
			})
			require.True(t, tgerr.Is(err, "DATA_INVALID"), "%v", err)

			type result struct {
				answer *tg.MessagesBotCallbackAnswer
				err    error
			}

			done := make(chan result, 1)

			go func() {
				a, err := api.MessagesGetBotCallbackAnswer(ctx, &tg.MessagesGetBotCallbackAnswerRequest{
					Peer: inputUser(botUser), MsgID: msg.ID, Data: []byte("ok"),
				})
				done <- result{a, err}
			}()

			q := next[*tg.UpdateBotCallbackQuery](t, updates)
			require.Equal(t, biba.ID, q.UserID)
			require.Equal(t, &tg.PeerUser{UserID: biba.ID}, q.Peer)
			require.Equal(t, 2, q.MsgID) // the bot's id: /start is its 1
			require.Equal(t, []byte("ok"), q.Data)
			require.NotZero(t, q.ChatInstance)

			require.NoError(t, srv.Run(ctx, bot, func(api *tg.Client) error {
				// Another query id is unknown.
				_, err := api.MessagesSetBotCallbackAnswer(ctx, &tg.MessagesSetBotCallbackAnswerRequest{
					QueryID: q.QueryID + 1, Message: "x",
				})
				require.True(t, tgerr.Is(err, "QUERY_ID_INVALID"), "%v", err)

				ok, err := api.MessagesSetBotCallbackAnswer(ctx, &tg.MessagesSetBotCallbackAnswerRequest{
					QueryID: q.QueryID, Message: "Done", Alert: true,
				})
				require.True(t, ok)

				return err
			}))

			r := <-done
			require.NoError(t, r.err)
			require.Equal(t, "Done", r.answer.Message)
			require.True(t, r.answer.Alert)

			return nil
		}))

		// The bot replaces the keyboard alone, then drops it with a text edit.
		require.NoError(t, srv.Run(ctx, bot, func(api *tg.Client) error {
			req := &tg.MessagesEditMessageRequest{Peer: inputUser(biba), ID: 2}
			req.SetReplyMarkup(menu("again"))

			if _, err := api.MessagesEditMessage(ctx, req); err != nil {
				return err
			}

			return nil
		}))

		require.NoError(t, srv.Run(ctx, user, func(api *tg.Client) error {
			msg := last(ctx, t, api, inputUser(botUser))
			require.Equal(t, "Menu", msg.Message)

			markup, _ := msg.GetReplyMarkup()
			require.Equal(t, menu("again"), markup)

			return nil
		}))

		require.NoError(t, srv.Run(ctx, bot, func(api *tg.Client) error {
			req := &tg.MessagesEditMessageRequest{Peer: inputUser(biba), ID: 2}
			req.SetMessage("Closed")

			_, err := api.MessagesEditMessage(ctx, req)

			return err
		}))

		require.NoError(t, srv.Run(ctx, user, func(api *tg.Client) error {
			msg := last(ctx, t, api, inputUser(botUser))
			require.Equal(t, "Closed", msg.Message)

			_, ok := msg.GetReplyMarkup()
			require.False(t, ok, "markup kept")

			return nil
		}))
	})
}

func TestBotCallbackNotABot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	srv := teledtest.NewMemory(t)
	from, _, _, boba := dm(ctx, t, srv, 1)

	require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
		_, err := api.MessagesGetBotCallbackAnswer(ctx, &tg.MessagesGetBotCallbackAnswerRequest{
			Peer: inputUser(boba), MsgID: 1, Data: []byte("x"),
		})
		require.True(t, tgerr.Is(err, "BOT_INVALID"), "%v", err)

		_, err = api.MessagesSetBotCallbackAnswer(ctx, &tg.MessagesSetBotCallbackAnswerRequest{QueryID: 1})
		require.True(t, tgerr.Is(err, "USER_BOT_REQUIRED"), "%v", err)

		return nil
	}))
}
