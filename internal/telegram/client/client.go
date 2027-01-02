package client

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	mathRand "math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	floodwait "github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/contrib/middleware/ratelimit"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/query"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	configManager "github.com/kumneger0/cligram/internal/config"
	"github.com/kumneger0/cligram/internal/telegram/shared"
	"github.com/kumneger0/cligram/internal/telegram/types"
	"golang.org/x/time/rate"
)

type Client struct {
	*telegram.Client
	ctx                   context.Context
	updateChannel         chan types.Notification
	loginToken            qrlogin.LoggedIn
	accountNotifySettings *types.AccountNotifySettings
	accountNotifyMu       sync.RWMutex
	account               string
}

func (c *Client) AccountName() string {
	if c == nil {
		return ""
	}
	return c.account
}

func (c *Client) LoginToken() qrlogin.LoggedIn {
	if c == nil {
		return nil
	}
	return c.loginToken
}

func (c *Client) GetAccountNotifySettings() *types.AccountNotifySettings {
	if c == nil {
		return nil
	}
	c.accountNotifyMu.RLock()
	defer c.accountNotifyMu.RUnlock()
	return c.accountNotifySettings
}

func (c *Client) SetAccountNotifySettings(ans *types.AccountNotifySettings) {
	if c == nil {
		return
	}
	c.accountNotifyMu.Lock()
	defer c.accountNotifyMu.Unlock()
	c.accountNotifySettings = ans
}

type Config struct {
	AppID         int
	AppHash       string
	UpdateChannel chan types.Notification
}

var Cligram *telegram.Client

var DhConfigRecvChannel = make(chan types.DHConfig)

func NewClient(ctx context.Context, config Config, account string) (*Client, error) {
	sessionStorage, err := newFileSessionStorage(account)
	if err != nil {
		return nil, types.NewTelegramError(types.ErrorCodeSessionFailed, "failed to create session storage", err)
	}

	var updateHandler telegram.UpdateHandler
	var loginToken qrlogin.LoggedIn
	noUpdates := false
	if config.UpdateChannel != nil {
		updateHandler, loginToken = newUpdateHandler(config.UpdateChannel)
	} else {
		dispatcher := tg.NewUpdateDispatcher()
		loginToken = qrlogin.OnLoginToken(dispatcher)
		updateHandler = dispatcher
	}

	waiter := floodwait.NewSimpleWaiter()

	options := telegram.Options{
		Middlewares: []telegram.Middleware{
			waiter,
			ratelimit.New(rate.Every(time.Millisecond*200), 3),
		},
		Device:         telegram.DeviceTDesktopWindows(),
		Resolver:       telegram.TDesktopResolver(),
		SessionStorage: sessionStorage,
		UpdateHandler:  updateHandler,
		NoUpdates:      noUpdates,
		OnDead: func(err error) {
			slog.Error("telegram connection is dead", "error", err)
		},
	}

	Cligram = telegram.NewClient(config.AppID, config.AppHash, options)

	return &Client{
		Client:        Cligram,
		ctx:           ctx,
		updateChannel: config.UpdateChannel,
		loginToken:    loginToken,
		account:       account,
	}, nil
}

func NewClientFromEnv(ctx context.Context, updateChannel chan types.Notification, telegramAPIID, telegramAPIHash, account string) (*Client, error) {
	appID, err := strconv.Atoi(telegramAPIID)
	if err != nil {
		return nil, types.NewTelegramError(types.ErrorCodeAuthFailed, "invalid TELEGRAM_API_ID", err)
	}

	return NewClient(ctx, Config{
		AppID:         appID,
		AppHash:       telegramAPIHash,
		UpdateChannel: updateChannel,
	}, account)
}

func (c *Client) GetAPI() *tg.Client {
	return c.Client.API()
}

func (c *Client) Context() context.Context {
	if c == nil || c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

func (c *Client) GenerateGAHash() ([]byte, *types.DHConfig, error) {
	dh, err := c.Client.API().MessagesGetDhConfig(c.ctx, &tg.MessagesGetDhConfigRequest{
		Version:      0,
		RandomLength: 256,
	})
	if err != nil {
		return nil, nil, types.NewTelegramError(types.ErrorCodeSessionFailed, "failed to get DH config", err)
	}

	if dhConfig, ok := dh.(*tg.MessagesDhConfig); ok {
		p := new(big.Int).SetBytes(dhConfig.P)
		g := big.NewInt(int64(dhConfig.G))

		a, err := rand.Int(rand.Reader, p)
		if err != nil {
			return nil, nil, err
		}

		gA := new(big.Int).Exp(g, a, p)

		hash := sha256.Sum256(gA.Bytes())
		gAHash := hash[:]
		return gAHash, &types.DHConfig{
			G:      int32(dhConfig.G),
			P:      dhConfig.P,
			A:      a,
			GA:     gA,
			GAHash: gAHash,
			Random: dhConfig.Random,
		}, nil
	}

	return nil, nil, types.NewTelegramError(types.ErrorCodeSessionFailed, "failed to generate GA hash", errors.New("DH config parsing not implemented"))
}

func (c *Client) CallUser(ctx context.Context, peer types.Peer) tea.Cmd {
	return func() tea.Msg {
		userID, err := strconv.ParseInt(peer.ID, 10, 64)
		if err != nil {
			slog.Error("failed to parse user ID for call", "error", err)
			return types.CallUserResponse{Err: err}
		}

		accessHash, err := strconv.ParseInt(peer.AccessHash, 10, 64)
		if err != nil {
			slog.Error("failed to parse access hash for call", "error", err)
			return types.CallUserResponse{UserID: &userID, Err: err}
		}

		callErr := InitiateP2PCall(ctx, userID, accessHash, c.updateChannel)
		if callErr != nil {
			slog.Error("P2P call failed", "userID", userID, "error", callErr)
		}

		return types.CallUserResponse{
			UserID: &userID,
			Err:    callErr,
		}
	}
}

func (c *Client) AcceptCall(ctx context.Context, userID int64) tea.Cmd {
	return func() tea.Msg {
		err := AcceptIncomingCall(ctx, userID)
		return types.CallAcceptedMsg{UserID: userID, Err: err}
	}
}

func (c *Client) DeclineCall(ctx context.Context, userID int64) tea.Cmd {
	return func() tea.Msg {
		err := DeclineIncomingCall(ctx, userID)
		return types.CallDeclinedMsg{UserID: userID, Err: err}
	}
}

func (c *Client) HangupCall(ctx context.Context, userID int64) tea.Cmd {
	return func() tea.Msg {
		err := HangupCall(ctx, userID)
		return types.CallHungUpMsg{UserID: userID, Err: err}
	}
}

func (c *Client) ToggleMute(userID int64) tea.Cmd {
	return func() tea.Msg {
		muted, err := ToggleCallMute(userID)
		return types.CallMuteToggledMsg{UserID: userID, Muted: muted, Err: err}
	}
}

func (c *Client) GetEntityInfo(entity *types.EntityPreviewInfo) tea.Cmd {
	if entity == nil {
		return nil
	}
	return func() tea.Msg {
		result, err := c.GetAPI().ContactsResolveUsername(
			c.ctx,
			&tg.ContactsResolveUsernameRequest{
				Username: entity.Entity,
			},
		)
		if err != nil {
			if err.Error() == "USERNAME_NOT_OCCUPIED" {
				return types.GetEntityInfoMsg{Response: nil, Err: errors.New("username not found")}
			}
			return types.GetEntityInfoMsg{Response: nil, Err: err}
		}
		info := &types.ResolvedPeerInfo{}
		switch peer := result.Peer.(type) {
		case *tg.PeerUser:
			for _, u := range result.Users {
				if user, ok := u.(*tg.User); ok && user.ID == peer.UserID {
					info.User = shared.ConvertTGUserToUserInfo(user)
				}
			}
		case *tg.PeerChannel:
			for _, c := range result.Chats {
				if channel, ok := c.(*tg.Channel); ok && channel.ID == peer.ChannelID {
					info.Channel = convertToChannelInfo(channel)
				}
			}
		case *tg.PeerChat:
			for _, c := range result.Chats {
				if chat, ok := c.(*tg.Chat); ok && chat.ID == peer.ChatID {
					info.Group = convertToChannelInfo(chat)
				}
			}
		}
		return types.GetEntityInfoMsg{Response: info, MessageIDs: entity.MessageID, Err: nil}
	}
}

func (c *Client) SendMessage(ctx context.Context, req types.SendMessageRequest) tea.Cmd {
	if req.IsFile {
		// even when not replying to a specific message
		return c.sendMedia(ctx, req.Peer, req.FilePath, req.Message, parseReplyID(req.ReplyToMessageID), req.RandID, req.TopMsgID)
	}
	return c.sendText(ctx, req.Peer, req.Message, parseReplyID(req.ReplyToMessageID), req.RandID, req.TopMsgID)
}

func (c *Client) sendText(ctx context.Context, peer types.Peer, text string, replyTo *int, randID int, topMsgID *int) tea.Cmd {
	return func() tea.Msg {
		inputPeer, err := shared.ConvertPeerToInputPeer(peer)
		if err != nil {
			return types.SendMessageMsg{Err: types.NewSendMessageError(err), RandID: randID}
		}

		var replyToClass tg.InputReplyToClass
		if replyTo != nil {
			reply := &tg.InputReplyToMessage{ReplyToMsgID: *replyTo}
			if topMsgID != nil && *topMsgID != 1 && *replyTo != *topMsgID {
				reply.TopMsgID = *topMsgID
				reply.SetFlags()
			}
			replyToClass = reply
		} else if topMsgID != nil {
			replyToClass = &tg.InputReplyToMessage{ReplyToMsgID: *topMsgID}
		}

		updateClass, err := c.GetAPI().MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
			Peer:     inputPeer,
			ReplyTo:  replyToClass,
			Message:  text,
			RandomID: mathRand.Int63(),
		})
		if err != nil {
			return types.SendMessageMsg{Err: types.NewSendMessageError(err), RandID: randID}
		}

		id, sentMsg := extractMessageDetails(updateClass, text)
		return types.SendMessageMsg{Response: &types.SendMessageResponse{MessageID: id, Message: sentMsg}, RandID: randID}
	}
}

func extractFromUpdateSlice(updates []tg.UpdateClass) (*int, *tg.Message) {
	var id *int
	var msg *tg.Message
	for _, up := range updates {
		switch x := up.(type) {
		case *tg.UpdateMessageID:
			i := x.ID
			id = &i
		case *tg.UpdateNewMessage:
			if m, ok := x.Message.(*tg.Message); ok {
				msg = m
				if id == nil {
					i := m.ID
					id = &i
				}
			}
		case *tg.UpdateNewChannelMessage:
			if m, ok := x.Message.(*tg.Message); ok {
				msg = m
				if id == nil {
					i := m.ID
					id = &i
				}
			}
		}
	}
	return id, msg
}

func extractMessageDetails(updateClass tg.UpdatesClass, sentText string) (*int, *tg.Message) {
	if updateClass == nil {
		return nil, nil
	}
	switch u := updateClass.(type) {
	case *tg.Updates:
		return extractFromUpdateSlice(u.Updates)
	case *tg.UpdatesCombined:
		return extractFromUpdateSlice(u.Updates)
	case *tg.UpdateShort:
		return extractFromUpdateSlice([]tg.UpdateClass{u.Update})
	case *tg.UpdateShortSentMessage:
		i := u.ID
		var msg *tg.Message
		if u.Media != nil {
			msg = &tg.Message{
				ID:       u.ID,
				Out:      u.Out,
				Date:     u.Date,
				Message:  sentText,
				Media:    u.Media,
				Entities: u.Entities,
			}
		}
		return &i, msg
	case *tg.UpdateShortMessage:
		i := u.ID
		return &i, nil
	case *tg.UpdateShortChatMessage:
		i := u.ID
		return &i, nil
	case *tg.UpdatesTooLong:
		slog.Debug("Unhandled UpdatesClass: UpdatesTooLong, no message ID extracted")
	default:
		slog.Debug("Unhandled UpdatesClass type", "type", u.TypeName())
	}
	return nil, nil
}

func (c *Client) sendMedia(ctx context.Context, peer types.Peer, filePath string, caption string, replyTo *int, randID int, topMsgID *int) tea.Cmd {
	return func() tea.Msg {
		inputPeer, err := shared.ConvertPeerToInputPeer(peer)
		if err != nil {
			return types.SendMessageMsg{Err: types.NewSendMessageError(err), RandID: randID}
		}

		messageID, sentMsg, err := c.sendMediaFile(ctx, filePath, caption, inputPeer, replyTo, topMsgID)
		if err != nil {
			return types.SendMessageMsg{Err: types.NewSendMessageError(err), RandID: randID}
		}

		return types.SendMessageMsg{Response: &types.SendMessageResponse{MessageID: messageID, Message: sentMsg}, RandID: randID}
	}
}

func (c *Client) sendMediaFile(ctx context.Context, path string, caption string, peer tg.InputPeerClass, replyTo *int, topMsgID *int) (*int, *tg.Message, error) {
	fileInfo, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}

	if fileInfo.IsDir() {
		return nil, nil, types.NewTelegramError(types.ErrorCodeInvalidFile, "file is a directory", nil)
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()

	upload := uploader.NewUpload(filepath.Base(path), file, fileInfo.Size())
	fileUpload, err := uploader.NewUploader(c.GetAPI()).Upload(ctx, upload)
	if err != nil {
		return nil, nil, types.NewTelegramError(types.ErrorCodeUploadFailed, "failed to upload file", err)
	}

	if _, err := file.Seek(0, 0); err != nil {
		return nil, nil, err
	}
	mimeType := shared.DetectMimeType(file, path)

	attributes := []tg.DocumentAttributeClass{
		&tg.DocumentAttributeFilename{FileName: filepath.Base(path)},
	}

	var replyToClass tg.InputReplyToClass
	if replyTo != nil {
		reply := &tg.InputReplyToMessage{ReplyToMsgID: *replyTo}
		if topMsgID != nil && *topMsgID != 1 && *replyTo != *topMsgID {
			reply.TopMsgID = *topMsgID
			reply.SetFlags()
		}
		replyToClass = reply
	} else if topMsgID != nil {
		replyToClass = &tg.InputReplyToMessage{ReplyToMsgID: *topMsgID}
	}

	sendMediaUpdateClass, err := c.GetAPI().MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
		Peer: peer,
		Media: &tg.InputMediaUploadedDocument{
			File:       fileUpload,
			MimeType:   mimeType,
			Attributes: attributes,
		},
		Message:  caption,
		RandomID: mathRand.Int63(),
		ReplyTo:  replyToClass,
	})
	if err != nil {
		return nil, nil, err
	}

	id, msg := extractMessageDetails(sendMediaUpdateClass, caption)
	return id, msg, nil
}

func (c *Client) GetMessages(ctx context.Context, req types.GetMessagesRequest) tea.Cmd {
	return c.GetChatHistoryCmd(ctx, req.Peer, req.Limit, req.OffsetID, req.TopMsgID)
}

func (c *Client) GetUserChats(ctx context.Context, chatType types.ChatType, offsetDate, offsetID int, limit ...int) tea.Cmd {
	return c.GetUserChatsCmd(ctx, chatType == types.BotChat, offsetDate, offsetID, limit...)
}

func (c *Client) GetUserChannels(ctx context.Context, isBroadCast bool, offsetDate, offsetID int, limit ...int) tea.Cmd {
	return c.GetChannelsCmd(ctx, isBroadCast, offsetDate, offsetID, limit...)
}

func (c *Client) GetChatHistoryCmd(ctx context.Context, peer types.Peer, limit int, offsetID *int, topMsgID *int) tea.Cmd {
	return func() tea.Msg {
		messages, err := c.GetChatHistory(ctx, peer, limit, offsetID, topMsgID)
		if err != nil {
			return types.GetMessagesMsg{PeerID: peer.ID, Messages: [50]types.FormattedMessage{}, Err: err}
		}
		var msgArray [50]types.FormattedMessage
		copy(msgArray[:], messages)
		return types.GetMessagesMsg{PeerID: peer.ID, Messages: msgArray}
	}
}

func (c *Client) GetChatHistory(ctx context.Context, peer types.Peer, limit int, offsetID *int, topMsgID *int) ([]types.FormattedMessage, error) {
	inputPeer, err := shared.ConvertPeerToInputPeer(peer)
	if err != nil {
		return nil, err
	}

	var history tg.MessagesMessagesClass
	if topMsgID != nil {
		// Use MessagesGetReplies for forum topic messages
		repliesReq := &tg.MessagesGetRepliesRequest{
			Peer:  inputPeer,
			MsgID: *topMsgID,
			Limit: limit,
		}
		if offsetID != nil {
			repliesReq.OffsetID = *offsetID
		}
		history, err = c.GetAPI().MessagesGetReplies(ctx, repliesReq)
	} else {
		req := &tg.MessagesGetHistoryRequest{Peer: inputPeer, Limit: limit}
		if offsetID != nil {
			req.OffsetID = *offsetID
			req.AddOffset = -(limit / 2)
		}
		history, err = c.GetAPI().MessagesGetHistory(ctx, req)
	}
	if err != nil {
		return nil, types.NewGetMessagesError(err)
	}

	entities, err := shared.GetMessageAndUserClasses(history)
	if err != nil {
		return nil, err
	}

	areWeInUserModeOrBotMode := peer.ChatType == types.BotChat || peer.ChatType == types.UserChat

	var userInfo *types.UserInfo
	var channel *types.ChannelInfo

	if areWeInUserModeOrBotMode {
		if id, err := strconv.ParseInt(peer.ID, 10, 64); err == nil {
			userInfo = getUserFromClasses(entities.Users, id)
		}
	} else {
		if id, err := strconv.ParseInt(peer.ID, 10, 64); err == nil {
			channel = getChannelFromClasses(entities.Chats, id)
		}
	}

	var formattedMessages []types.FormattedMessage
	for _, msgClass := range entities.Messages {
		if msg, ok := msgClass.(*tg.Message); ok {
			if areWeInUserModeOrBotMode {
				formattedMessage := shared.FormatMessage(msg, userInfo, entities.Messages)
				formattedMessage.PeerID = &peer.ID
				formattedMessages = append(formattedMessages, *formattedMessage)
			} else if peer.ChatType == types.GroupChat {
				formattedMessage := shared.FormatGroupMessage(msg, peer.ID, entities.Users, entities.Chats, entities.Messages)
				formattedMessage.PeerID = &peer.ID
				formattedMessages = append(formattedMessages, *formattedMessage)
			} else {
				formattedMessage := shared.FormatMessage(msg, channel, entities.Messages)
				formattedMessage.PeerID = &peer.ID
				formattedMessages = append(formattedMessages, *formattedMessage)
			}
		} else if sMsg, ok := msgClass.(*tg.MessageService); ok {
			formattedMessage := shared.FormatServiceMessage(sMsg, entities.Users, entities.Chats)
			if formattedMessage != nil {
				formattedMessage.PeerID = &peer.ID
				formattedMessages = append(formattedMessages, *formattedMessage)
			}
		}
	}

	slices.Reverse(formattedMessages)
	return formattedMessages, nil
}

func (c *Client) GetUserChatsCmd(ctx context.Context, isBot bool, offsetDate, offsetID int, limit ...int) tea.Cmd {
	return func() tea.Msg {
		result, err := c.getUserChats(ctx, isBot, offsetDate, offsetID, limit...)
		return types.UserChatsMsg{Response: &result, Err: err, IsBot: isBot}
	}
}

func (c *Client) GetChannelsCmd(ctx context.Context, isBroadCast bool, offsetDate, offsetID int, limit ...int) tea.Cmd {
	return func() tea.Msg {
		result, err := c.getChannels(ctx, isBroadCast, offsetDate, offsetID, limit...)
		if isBroadCast {
			return types.ChannelsMsg{Response: &result, Err: err}
		}
		return types.GroupsMsg{Response: &result, Err: err}
	}
}

func (c *Client) GetChannelForums(peer types.Peer) tea.Cmd {
	return func() tea.Msg {
		var forums []types.ForumTopicInfo
		inputPeer, err := shared.ConvertPeerToInputPeer(peer)
		if err != nil {
			slog.Error(err.Error())
			return types.GetChannelForumsResponseMsg{
				Forums: nil,
				Err:    err,
			}
		}
		request := &tg.MessagesGetForumTopicsRequest{
			Peer:  inputPeer,
			Limit: 100,
		}
		forumTopics, err := c.Client.API().MessagesGetForumTopics(c.ctx, request)
		if err != nil {
			slog.Error(err.Error())
			return types.GetChannelForumsResponseMsg{
				Forums: nil,
				Err:    err,
			}
		}
		for _, topicClass := range forumTopics.Topics {
			topic, ok := topicClass.(*tg.ForumTopic)
			if !ok {
				continue
			}
			forums = append(forums, types.ForumTopicInfo{
				ID:          topic.GetID(),
				TopicTitle:  topic.Title,
				UnreadCount: topic.UnreadCount,
			})
		}
		return types.GetChannelForumsResponseMsg{
			Forums: forums,
			Err:    nil,
		}
	}
}

func (c *Client) FetchAccountNotifySettings(ctx context.Context) (*types.AccountNotifySettings, error) {
	if c == nil || c.GetAPI() == nil {
		return nil, errors.New("client or API is not initialized")
	}

	ans := &types.AccountNotifySettings{}

	if res, err := c.GetAPI().AccountGetNotifySettings(ctx, &tg.InputNotifyUsers{}); err == nil {
		ans.Users = res
	} else {
		slog.Warn("failed to fetch user account notify settings", "error", err)
	}

	if res, err := c.GetAPI().AccountGetNotifySettings(ctx, &tg.InputNotifyChats{}); err == nil {
		ans.Chats = res
	} else {
		slog.Warn("failed to fetch chat account notify settings", "error", err)
	}

	if res, err := c.GetAPI().AccountGetNotifySettings(ctx, &tg.InputNotifyBroadcasts{}); err == nil {
		ans.Broadcasts = res
	} else {
		slog.Warn("failed to fetch broadcast account notify settings", "error", err)
	}

	c.SetAccountNotifySettings(ans)
	return ans, nil
}

func (c *Client) GetAllChats(ctx context.Context, offsetDate int, offsetID int, limit ...int) tea.Cmd {
	return func() tea.Msg {
		tCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		ds, err := c.getAllDialogs(tCtx, offsetDate, offsetID, limit...)
		if err != nil {
			return types.GetAllChatsResponseMSG{Chats: types.AllChats{}, Err: types.NewTelegramError(types.ErrorCodeGetMessagesFailed, "failed to get dialogs", err)}
		}
		if ds == nil {
			return types.GetAllChatsResponseMSG{Chats: types.AllChats{}, Err: nil}
		}

		var users []types.UserInfo
		var bots []types.UserInfo
		var channels []types.ChannelInfo
		var groups []types.ChannelInfo

		for _, item := range ds.Ordered {
			switch v := item.(type) {
			case types.UserInfo:
				if v.IsBot {
					bots = append(bots, v)
				} else {
					users = append(users, v)
				}
			case types.ChannelInfo:
				if v.IsBroadcast {
					channels = append(channels, v)
				} else {
					groups = append(groups, v)
				}
			}
		}

		ans, _ := c.FetchAccountNotifySettings(tCtx)

		return types.GetAllChatsResponseMSG{
			Chats: types.AllChats{
				All:                   ds.Ordered,
				PrivateChats:          users,
				Bots:                  bots,
				Channels:              channels,
				Groups:                groups,
				AccountNotifySettings: ans,
				OffsetDate:            ds.OffsetDate,
				OffsetID:              ds.OffsetID,
			},
			Err: nil,
		}
	}
}

func (c *Client) getUserChats(ctx context.Context, isBot bool, offsetDate, offsetID int, limit ...int) (types.GetUserChatsResult, error) {
	ds, err := c.getAllDialogs(ctx, offsetDate, offsetID, limit...)
	if err != nil {
		return types.GetUserChatsResult{}, types.NewTelegramError(types.ErrorCodeGetMessagesFailed, "failed to get dialogs", err)
	}
	if ds == nil {
		return types.GetUserChatsResult{Data: []types.UserInfo{}}, nil
	}

	var users []types.UserInfo
	for _, item := range ds.Ordered {
		if u, ok := item.(types.UserInfo); ok && u.IsBot == isBot {
			users = append(users, u)
		}
	}

	return types.GetUserChatsResult{Data: users, OffsetDate: ds.OffsetDate, OffsetID: ds.OffsetID}, nil
}

func (c *Client) getChannels(ctx context.Context, isBroadCast bool, offsetDate, offsetID int, limit ...int) (types.GetChannelsResult, error) {
	ds, err := c.getAllDialogs(ctx, offsetDate, offsetID, limit...)
	if err != nil {
		return types.GetChannelsResult{}, types.NewTelegramError(types.ErrorCodeGetMessagesFailed, "failed to get dialogs", err)
	}
	if ds == nil {
		return types.GetChannelsResult{Data: []types.ChannelInfo{}}, nil
	}

	var channels []types.ChannelInfo
	for _, item := range ds.Ordered {
		if ch, ok := item.(types.ChannelInfo); ok && ch.IsBroadcast == isBroadCast {
			channels = append(channels, ch)
		}
	}

	return types.GetChannelsResult{Data: channels, OffsetDate: ds.OffsetDate, OffsetID: ds.OffsetID}, nil
}

func (c *Client) GetChannelInfo(ctx context.Context, peer types.Peer) (*types.ChannelInfo, error) {
	channelID, err := strconv.ParseInt(peer.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	accessHash, err := strconv.ParseInt(peer.AccessHash, 10, 64)
	if err != nil {
		return nil, err
	}

	chatClass, err := c.GetAPI().ChannelsGetChannels(ctx, []tg.InputChannelClass{
		&tg.InputChannel{ChannelID: channelID, AccessHash: accessHash},
	})
	if err != nil {
		return nil, err
	}

	messageChatClass, ok := chatClass.(*tg.MessagesChats)
	if !ok || len(messageChatClass.Chats) == 0 {
		return nil, errors.New("failed to get channel info")
	}

	chat, ok := messageChatClass.Chats[0].(*tg.Channel)
	if !ok {
		return nil, errors.New("unexpected chat type")
	}

	return &types.ChannelInfo{
		ChannelTitle:      chat.Title,
		Username:          &chat.Username,
		ID:                peer.ID,
		AccessHash:        strconv.FormatInt(chat.AccessHash, 10),
		IsCreator:         chat.Creator,
		IsBroadcast:       chat.Broadcast,
		ParticipantsCount: &chat.ParticipantsCount,
	}, nil
}

func (c *Client) UserInfoFromPeerClass(ctx context.Context, peerClass *tg.PeerUser) *types.UserInfo {
	userClasses, err := c.GetAPI().UsersGetUsers(ctx, []tg.InputUserClass{
		&tg.InputUser{UserID: peerClass.UserID},
	})
	if err != nil || len(userClasses) == 0 {
		return nil
	}
	user, ok := userClasses[0].(*tg.User)
	if !ok {
		return nil
	}
	return shared.ConvertTGUserToUserInfo(user)
}

func (c *Client) DeleteMessage(ctx context.Context, req types.DeleteMessageRequest) (types.DeleteMessageResponse, error) {
	_, err := c.GetAPI().MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{
		Revoke: true,
		ID:     []int{req.MessageID},
	})
	if err != nil {
		return types.DeleteMessageResponse{Status: "failed"}, types.NewDeleteMessageError(err)
	}
	return types.DeleteMessageResponse{Status: "success"}, nil
}

func (c *Client) EditMessage(ctx context.Context, req types.EditMessageRequest) types.EditMessageMsg {
	inputPeer, err := shared.ConvertPeerToInputPeer(req.Peer)
	if err != nil {
		return types.EditMessageMsg{Err: types.NewEditMessageError(err)}
	}

	_, err = c.GetAPI().MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{
		Peer:    inputPeer,
		ID:      req.MessageID,
		Message: req.NewMessage,
	})
	if err != nil {
		return types.EditMessageMsg{Err: types.NewEditMessageError(err)}
	}
	return types.EditMessageMsg{Response: true, UpdatedMessage: req.NewMessage}
}

func (c *Client) ForwardMessages(ctx context.Context, req types.ForwardMessagesRequest) error {
	fromPeer, err := shared.ConvertPeerToInputPeer(req.FromPeer)
	if err != nil {
		return types.NewForwardMessageError(err)
	}

	toPeer, err := shared.ConvertPeerToInputPeer(req.ToPeer)
	if err != nil {
		return types.NewForwardMessageError(err)
	}

	_, err = c.GetAPI().MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{
		FromPeer: fromPeer,
		ToPeer:   toPeer,
		ID:       req.MessageIDs,
		RandomID: []int64{mathRand.Int63()},
	})
	if err != nil {
		return types.NewForwardMessageError(err)
	}
	return nil
}

func (c *Client) MarkMessagesAsRead(ctx context.Context, req types.MarkAsReadRequest) tea.Cmd {
	return func() tea.Msg {
		inputPeer, err := shared.ConvertPeerToInputPeer(req.Peer)
		if err != nil {
			return types.MarkMessagesAsReadMsg{Err: err}
		}

		_, err = c.GetAPI().MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{Peer: inputPeer})
		if err != nil {
			return types.MarkMessagesAsReadMsg{Err: err}
		}
		return types.MarkMessagesAsReadMsg{Response: true}
	}
}

func (c *Client) SetUserTyping(ctx context.Context, req types.SetTypingRequest) error {
	inputPeer, err := shared.ConvertPeerToInputPeer(req.Peer)
	if err != nil {
		slog.Error("SetUserTyping convert peer failed", "peerID", req.Peer.ID, "chatType", req.Peer.ChatType, "error", err)
		return err
	}

	setTypingReq := &tg.MessagesSetTypingRequest{
		Peer:   inputPeer,
		Action: &tg.SendMessageTypingAction{},
	}
	if req.TopMsgID != nil {
		setTypingReq.SetTopMsgID(*req.TopMsgID)
	}

	slog.Debug("MessagesSetTyping sending to Telegram", "peerID", req.Peer.ID, "chatType", req.Peer.ChatType, "accessHash", req.Peer.AccessHash)
	res, err := c.GetAPI().MessagesSetTyping(ctx, setTypingReq)
	if err != nil {
		return types.NewTelegramError(types.ErrorCodeSendFailed, "failed to set typing", err)
	}
	slog.Debug("MessagesSetTyping response", "peerID", req.Peer.ID, "ok", res)
	return nil
}

func (c *Client) GetUserInfo(ctx context.Context, userID int64) (*types.UserInfo, error) {
	userClasses, err := c.GetAPI().UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUser{UserID: userID}})
	if err != nil || len(userClasses) == 0 {
		return nil, types.NewUserNotFoundError(userID)
	}
	tgUser, ok := userClasses[0].(*tg.User)
	if !ok {
		return nil, types.NewUserNotFoundError(userID)
	}
	return shared.ConvertTGUserToUserInfo(tgUser), nil
}

func (c *Client) GetUserStatus(ctx context.Context, userID int64) (*types.UserStatus, error) {
	userClasses, err := c.GetAPI().UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUser{UserID: userID}})
	if err != nil || len(userClasses) == 0 {
		return nil, types.NewUserNotFoundError(userID)
	}
	tgUser, ok := userClasses[0].(*tg.User)
	if !ok {
		return nil, types.NewUserNotFoundError(userID)
	}

	var lastSeen time.Time
	isOnline := false
	if tgUser.Status != nil {
		switch s := tgUser.Status.(type) {
		case *tg.UserStatusOnline:
			isOnline = true
		case *tg.UserStatusOffline:
			lastSeen = time.Unix(int64(s.WasOnline), 0)
		}
	}
	return &types.UserStatus{IsOnline: isOnline, LastSeen: lastSeen}, nil
}

func (c *Client) SearchUsers(ctx context.Context, searchQuery string) {
	users, err := c.searchUsers(ctx, searchQuery)
	c.updateChannel <- types.Notification{
		SearchResult: &types.SearchUsersMsg{
			Response: &users,
			Err:      err,
		},
	}
}

func (c *Client) searchUsers(ctx context.Context, q string) ([]types.UserInfo, error) {
	searchResult, err := c.GetAPI().ContactsSearch(ctx, &tg.ContactsSearchRequest{Q: q, Limit: 50})
	if err != nil {
		return nil, types.NewTelegramError(types.ErrorCodeUserNotFound, "failed to search users", err)
	}

	var users []types.UserInfo
	for _, userClass := range searchResult.Users {
		if tgUser, ok := userClass.(*tg.User); ok {
			users = append(users, *shared.ConvertTGUserToUserInfo(tgUser))
		}
	}
	return users, nil
}

func (c *Client) GetAvailableReactions(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		result, err := c.GetAPI().MessagesGetAvailableReactions(ctx, 0)
		if err != nil {
			slog.Error(err.Error())
			return types.AvailableReactions{Err: err}
		}

		var reactions []types.Reaction
		switch r := result.(type) {
		case *tg.MessagesAvailableReactions:
			for _, reaction := range r.Reactions {
				reactions = append(reactions, types.Reaction{AvailableReaction: reaction})
			}
		}
		return types.AvailableReactions{Reactions: reactions}
	}
}

func (c *Client) SendReaction(ctx context.Context, req types.SendReactionRequest) tea.Cmd {
	return func() tea.Msg {
		inputPeer, err := shared.ConvertPeerToInputPeer(req.Peer)
		if err != nil {
			return types.SendReactionResponseMsg{Err: err}
		}

		var reactionClasses []tg.ReactionClass
		if !req.Remove {
			reactionClasses = append(reactionClasses, &tg.ReactionEmoji{Emoticon: req.Emoticon})
		}

		_, err = c.GetAPI().MessagesSendReaction(ctx, &tg.MessagesSendReactionRequest{
			Peer:     inputPeer,
			MsgID:    req.MessageID,
			Reaction: reactionClasses,
		})
		if err != nil {
			return types.SendReactionResponseMsg{Err: err, MessageID: req.MessageID, Emoticon: req.Emoticon}
		}
		return types.SendReactionResponseMsg{Response: true, MessageID: req.MessageID, Emoticon: req.Emoticon}
	}
}

func (c *Client) GetAllStories(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		allUserStoriesClass, err := c.GetAPI().StoriesGetAllStories(ctx, &tg.StoriesGetAllStoriesRequest{})
		if err != nil {
			slog.Error(context.Canceled.Error())
			return nil
		}
		allUserStories, ok := allUserStoriesClass.(*tg.StoriesAllStories)
		if !ok {
			return nil
		}

		var AllStories []types.Stories
		for _, peerStorie := range allUserStories.PeerStories {
			peerUser, ok := peerStorie.Peer.(*tg.PeerUser)
			if !ok {
				continue
			}

			userClass, err := c.GetAPI().UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUser{UserID: peerUser.UserID}})
			if err != nil || len(userClass) == 0 {
				continue
			}

			tgUser, ok := userClass[0].(*tg.User)
			if !ok {
				continue
			}

			userInfo := shared.ConvertTGUserToUserInfo(tgUser)
			userInfo.HasStories = true

			for _, storyItemClass := range peerStorie.Stories {
				storyItem, ok := storyItemClass.(*tg.StoryItem)
				if !ok {
					continue
				}
				var fileRef []byte
				mediaType := "photo"
				switch item := storyItem.Media.(type) {
				case *tg.MessageMediaDocument:
					mediaType = "video"
					documentClass, ok := item.GetDocument()
					if !ok {
						continue
					}
					document, ok := documentClass.(*tg.Document)
					if !ok {
						continue
					}
					fileRef = document.FileReference
				case *tg.MessageMediaPhoto:
					mediaType = "photo"
					photoClass, ok := item.GetPhoto()
					if !ok {
						continue
					}
					photo, ok := photoClass.(*tg.Photo)
					if !ok {
						continue
					}
					fileRef = photo.FileReference
				}

				var storyDate, expireDate time.Time
				if storyItem.Date > 0 {
					storyDate = time.Unix(int64(storyItem.Date), 0)
				}
				if storyItem.ExpireDate > 0 {
					expireDate = time.Unix(int64(storyItem.ExpireDate), 0)
				}

				AllStories = append(AllStories, types.Stories{
					UserInfo:   *userInfo,
					ID:         storyItem.ID,
					Data:       fileRef,
					Date:       storyDate,
					ExpireDate: expireDate,
					Caption:    storyItem.Caption,
					MediaType:  mediaType,
					IsPinned:   storyItem.Pinned,
				})
			}
		}

		return types.GetAllStoriesMsg{Stories: AllStories}
	}
}

func (c *Client) GetPeerStories(ctx context.Context, peer types.Peer) tea.Cmd {
	return func() tea.Msg {
		inputPeer, err := shared.ConvertPeerToInputPeer(peer)
		if err != nil {
			return types.StoriesDownloadStatusMsg{IDs: []int{}, Err: err, Peer: peer}
		}
		peerUserStories, err := c.GetAPI().StoriesGetPeerStories(ctx, inputPeer)
		if err != nil {
			return types.StoriesDownloadStatusMsg{IDs: []int{}, Err: err, Peer: peer}
		}

		homeDir, _ := os.UserHomeDir()
		cligramDir := filepath.Join(homeDir, ".cligram")
		var readStoriesIDs []int
		for _, v := range peerUserStories.Stories.Stories {
			if storyItem, ok := v.(*tg.StoryItem); ok {
				id, err := shared.DownloadStoryMedia(ctx, c.Client, storyItem, cligramDir, peer.ID)
				if err != nil {
					continue
				}
				readStoriesIDs = append(readStoriesIDs, *id)
			}
		}

		if len(readStoriesIDs) != 0 {
			maxID := slices.Max(readStoriesIDs)
			if configManager.GetConfig().ReadStories {
				if readErr := shared.ReadStories(ctx, c.Client, peer, maxID); readErr != nil {
					slog.Error("failed to mark stories as read", "err", readErr)
				}
			}
			return types.StoriesDownloadStatusMsg{IDs: readStoriesIDs, Done: true, Peer: peer}
		}
		return types.StoriesDownloadStatusMsg{
			IDs:  []int{},
			Done: false,
			Err:  errors.New("failed to download story"),
			Peer: peer,
		}
	}
}

func (c *Client) GetGroupMembers(ctx context.Context, peer types.Peer, offset int) tea.Cmd {
	return func() tea.Msg {
		members, totalCount, err := c.fetchGroupMembers(ctx, peer, offset)
		return types.GetGroupMembersMsg{
			PeerID:     peer.ID,
			Offset:     offset,
			Members:    members,
			TotalCount: totalCount,
			Err:        err,
		}
	}
}

func (c *Client) fetchGroupMembers(ctx context.Context, peer types.Peer, offset int) ([]types.GroupMemberInfo, int, error) {
	chatID, err := strconv.ParseInt(peer.ID, 10, 64)
	if err != nil {
		return nil, 0, fmt.Errorf("invalid peer ID: %w", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// Supergroups and channels
	if peer.ChatType == types.ChannelChat || peer.AccessHash != "" {
		var accessHash int64
		if peer.AccessHash != "" {
			accessHash, err = strconv.ParseInt(peer.AccessHash, 10, 64)
			if err != nil {
				return nil, 0, fmt.Errorf("invalid access hash: %w", err)
			}
		}
		req := &tg.ChannelsGetParticipantsRequest{
			Channel: &tg.InputChannel{
				ChannelID:  chatID,
				AccessHash: accessHash,
			},
			Filter: &tg.ChannelParticipantsRecent{},
			Offset: offset,
			Limit:  200,
		}
		res, err := c.GetAPI().ChannelsGetParticipants(callCtx, req)
		if err != nil {
			return nil, 0, err
		}

		participants, ok := res.(*tg.ChannelsChannelParticipants)
		if !ok {
			return []types.GroupMemberInfo{}, 0, nil
		}
		return parseChannelParticipants(participants), participants.Count, nil
	}

	// Basic groups
	if offset > 0 {
		return []types.GroupMemberInfo{}, 0, nil
	}
	res, err := c.GetAPI().MessagesGetFullChat(callCtx, chatID)
	if err != nil {
		return nil, 0, err
	}
	members := parseBasicChatParticipants(res)
	return members, len(members), nil
}

func (c *Client) SearchGroupMembers(ctx context.Context, peer types.Peer, searchQuery string) tea.Cmd {
	return func() tea.Msg {
		members, totalCount, err := c.searchGroupMembers(ctx, peer, searchQuery)
		return types.SearchGroupMembersMsg{
			PeerID:     peer.ID,
			Query:      searchQuery,
			Members:    members,
			TotalCount: totalCount,
			Err:        err,
		}
	}
}

func (c *Client) searchGroupMembers(ctx context.Context, peer types.Peer, searchQuery string) ([]types.GroupMemberInfo, int, error) {
	chatID, err := strconv.ParseInt(peer.ID, 10, 64)
	if err != nil {
		return nil, 0, fmt.Errorf("invalid peer ID: %w", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// Supergroups and channels
	if peer.ChatType == types.ChannelChat || peer.AccessHash != "" {
		var accessHash int64
		if peer.AccessHash != "" {
			accessHash, err = strconv.ParseInt(peer.AccessHash, 10, 64)
			if err != nil {
				return nil, 0, fmt.Errorf("invalid access hash: %w", err)
			}
		}
		req := &tg.ChannelsGetParticipantsRequest{
			Channel: &tg.InputChannel{
				ChannelID:  chatID,
				AccessHash: accessHash,
			},
			Filter: &tg.ChannelParticipantsSearch{
				Q: searchQuery,
			},
			Offset: 0,
			Limit:  200,
		}
		res, err := c.GetAPI().ChannelsGetParticipants(callCtx, req)
		if err != nil {
			return nil, 0, err
		}

		participants, ok := res.(*tg.ChannelsChannelParticipants)
		if !ok {
			return []types.GroupMemberInfo{}, 0, nil
		}
		return parseChannelParticipants(participants), participants.Count, nil
	}

	// Basic groups: fetch from MessagesGetFullChat and filter in-memory
	res, err := c.GetAPI().MessagesGetFullChat(callCtx, chatID)
	if err != nil {
		return nil, 0, err
	}
	allMembers := parseBasicChatParticipants(res)
	queryLower := strings.ToLower(strings.TrimSpace(searchQuery))
	var filtered []types.GroupMemberInfo
	for _, m := range allMembers {
		if strings.Contains(strings.ToLower(m.FilterValue()), queryLower) {
			filtered = append(filtered, m)
		}
	}
	return filtered, len(allMembers), nil
}

func buildUserMap(users []tg.UserClass) map[int64]*tg.User {
	userMap := make(map[int64]*tg.User, len(users))
	for _, uClass := range users {
		if u, ok := uClass.(*tg.User); ok {
			userMap[u.ID] = u
		}
	}
	return userMap
}

func parseChannelParticipants(participants *tg.ChannelsChannelParticipants) []types.GroupMemberInfo {
	if participants == nil {
		return []types.GroupMemberInfo{}
	}

	userMap := buildUserMap(participants.Users)

	var members []types.GroupMemberInfo
	for _, pClass := range participants.Participants {
		var userID int64
		var role types.GroupMemberRole
		var customTitle string

		switch p := pClass.(type) {
		case *tg.ChannelParticipantCreator:
			userID = p.UserID
			role = types.MemberRoleOwner
			customTitle = p.Rank
		case *tg.ChannelParticipantAdmin:
			userID = p.UserID
			role = types.MemberRoleAdmin
			customTitle = p.Rank
		case *tg.ChannelParticipant:
			userID = p.UserID
			role = types.MemberRoleMember
		case *tg.ChannelParticipantSelf:
			userID = p.UserID
			role = types.MemberRoleMember
		default:
			continue
		}

		u, exists := userMap[userID]
		if !exists {
			continue
		}
		userInfo := shared.ConvertTGUserToUserInfo(u)
		members = append(members, types.GroupMemberInfo{
			User:        *userInfo,
			Role:        role,
			CustomTitle: customTitle,
		})
	}
	return members
}

func parseBasicChatParticipants(res *tg.MessagesChatFull) []types.GroupMemberInfo {
	if res == nil {
		return []types.GroupMemberInfo{}
	}

	fullChat, ok := res.FullChat.(*tg.ChatFull)
	if !ok || fullChat.Participants == nil {
		return []types.GroupMemberInfo{}
	}

	chatParticipants, ok := fullChat.Participants.(*tg.ChatParticipants)
	if !ok {
		return []types.GroupMemberInfo{}
	}

	userMap := buildUserMap(res.Users)

	var members []types.GroupMemberInfo
	for _, pClass := range chatParticipants.Participants {
		var userID int64
		var role types.GroupMemberRole
		var customTitle string

		switch p := pClass.(type) {
		case *tg.ChatParticipantCreator:
			userID = p.UserID
			role = types.MemberRoleOwner
		case *tg.ChatParticipantAdmin:
			userID = p.UserID
			role = types.MemberRoleAdmin
		case *tg.ChatParticipant:
			userID = p.UserID
			role = types.MemberRoleMember
		default:
			continue
		}

		u, exists := userMap[userID]
		if !exists {
			continue
		}
		userInfo := shared.ConvertTGUserToUserInfo(u)
		members = append(members, types.GroupMemberInfo{
			User:        *userInfo,
			Role:        role,
			CustomTitle: customTitle,
		})
	}
	return members
}

type dialogsResult struct {
	Chats      []tg.ChatClass
	Users      []*tg.User
	Dialogs    []*tg.Dialog
	Ordered    []types.FilterableItem
	OffsetDate int
	OffsetID   int
}

func applyDialogMetadata(d *tg.Dialog, unreadCount *int, notifySettings **tg.PeerNotifySettings, readInboxMaxID *int, readOutboxMaxID *int) {
	if d != nil {
		*unreadCount = d.UnreadCount
		*notifySettings = &d.NotifySettings
		*readInboxMaxID = d.ReadInboxMaxID
		*readOutboxMaxID = d.ReadOutboxMaxID
	}
}

func (c *Client) getAllDialogs(ctx context.Context, offsetDate, offsetID int, limit ...int) (*dialogsResult, error) {
	fetchLimit := 50
	if len(limit) > 0 && limit[0] > 0 {
		fetchLimit = limit[0]
	}
	batchSize := 20
	if fetchLimit > 50 {
		batchSize = 50
	}
	q := query.NewQuery(c.GetAPI())
	it := dialogs.NewIterator(q.GetDialogs().OffsetID(offsetID).OffsetDate(offsetDate).BatchSize(batchSize), fetchLimit)

	var result dialogsResult
	result.OffsetDate = -1
	result.OffsetID = -1

	for it.Next(ctx) {
		value := it.Value()

		var d *tg.Dialog
		if dialog, ok := value.Dialog.(*tg.Dialog); ok {
			d = dialog
			result.Dialogs = append(result.Dialogs, dialog)
		}

		if user, ok := value.Peer.(*tg.InputPeerUser); ok {
			for _, u := range value.Entities.Users() {
				if u.ID == user.UserID {
					result.Users = append(result.Users, u)
					userInfo := shared.ConvertTGUserToUserInfo(u)
					applyDialogMetadata(d, &userInfo.UnreadCount, &userInfo.NotifySettings, &userInfo.ReadInboxMaxID, &userInfo.ReadOutboxMaxID)
					result.Ordered = append(result.Ordered, *userInfo)
					break
				}
			}
		}
		if peerChat, ok := value.Peer.(*tg.InputPeerChat); ok {
			if chat, ok := value.Entities.Chat(peerChat.ChatID); ok {
				result.Chats = append(result.Chats, chat)
				if info := convertToChannelInfo(chat); info != nil {
					applyDialogMetadata(d, &info.UnreadCount, &info.NotifySettings, &info.ReadInboxMaxID, &info.ReadOutboxMaxID)
					result.Ordered = append(result.Ordered, *info)
				}
			}
		}
		if channel, ok := value.Peer.(*tg.InputPeerChannel); ok {
			if chat, ok := value.Entities.Channel(channel.ChannelID); ok {
				result.Chats = append(result.Chats, chat)
				if info := convertToChannelInfo(chat); info != nil {
					applyDialogMetadata(d, &info.UnreadCount, &info.NotifySettings, &info.ReadInboxMaxID, &info.ReadOutboxMaxID)
					info.IsForum = chat.GetForum()
					result.Ordered = append(result.Ordered, *info)
				}
			}
		}
		result.OffsetDate = value.Last.GetDate()
		result.OffsetID = value.Last.GetID()
	}

	if err := it.Err(); err != nil {
		return nil, err
	}
	return &result, nil
}

func getUserFromClasses(users []tg.UserClass, peerID int64) *types.UserInfo {
	for _, userClass := range users {
		if user, ok := userClass.(*tg.User); ok && user.ID == peerID {
			return shared.ConvertTGUserToUserInfo(user)
		}
	}
	return nil
}

func getChannelFromClasses(chats []tg.ChatClass, peerID int64) *types.ChannelInfo {
	for _, chatClass := range chats {
		if channel, ok := chatClass.(*tg.Channel); ok && channel.ID == peerID {
			return convertToChannelInfo(channel)
		}
		if chat, ok := chatClass.(*tg.Chat); ok && chat.ID == peerID {
			return convertToChannelInfo(chat)
		}
	}
	return nil
}

func convertToChannelInfo[T *tg.Channel | *tg.Chat](channel T) *types.ChannelInfo {
	switch v := any(channel).(type) {
	case *tg.Channel:
		var isMuted bool
		if banned, ok := v.GetBannedRights(); ok && banned.SendMessages {
			isMuted = true
		} else if defBanned, ok := v.GetDefaultBannedRights(); ok && defBanned.SendMessages && !v.Creator {
			if admin, ok := v.GetAdminRights(); !ok || !admin.PostMessages {
				isMuted = true
			}
		}
		return &types.ChannelInfo{
			ChannelTitle:      v.Title,
			Username:          &v.Username,
			ID:                strconv.FormatInt(v.ID, 10),
			AccessHash:        strconv.FormatInt(v.AccessHash, 10),
			IsCreator:         v.Creator,
			IsBroadcast:       v.Broadcast,
			IsForum:           v.GetForum(),
			ParticipantsCount: &v.ParticipantsCount,
			IsLeft:            v.Left,
			JoinRequest:       v.JoinRequest,
			IsMuted:           isMuted,
		}
	case *tg.Chat:
		var isMuted bool
		if defBanned, ok := v.GetDefaultBannedRights(); ok && defBanned.SendMessages && !v.Creator {
			if _, ok := v.GetAdminRights(); !ok {
				isMuted = true
			}
		}
		return &types.ChannelInfo{
			ChannelTitle:      v.Title,
			ID:                strconv.FormatInt(v.ID, 10),
			Username:          nil,
			IsCreator:         v.Creator,
			IsForum:           false,
			IsBroadcast:       false,
			ParticipantsCount: &v.ParticipantsCount,
			IsLeft:            v.Left,
			JoinRequest:       false,
			IsMuted:           isMuted,
		}
	}
	return nil
}

func parseReplyID(replyID string) *int {
	if replyID == "" {
		return nil
	}
	if id, err := strconv.Atoi(replyID); err == nil {
		return &id
	}
	return nil
}

func (c *Client) GetMe(ctx context.Context) (*types.UserInfo, error) {
	userClass, err := c.GetAPI().UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUserSelf{}})
	if err != nil || len(userClass) == 0 {
		return nil, errors.New("failed to get current user info")
	}
	user, ok := userClass[0].(*tg.User)
	if !ok {
		return nil, errors.New("unexpected user type")
	}
	return shared.ConvertTGUserToUserInfo(user), nil
}

func (c *Client) GetSingleMessage(ctx context.Context, peer types.Peer, messageID int) tea.Cmd {
	return func() tea.Msg {
		inputPeer, err := shared.ConvertPeerToInputPeer(peer)
		if err != nil {
			return types.SingleMessageMsg{Err: err}
		}

		var id tg.InputMessageClass = &tg.InputMessageID{ID: messageID}
		var messagesClass tg.MessagesMessagesClass

		if peer.ChatType == types.ChannelChat || peer.ChatType == types.GroupChat {
			inputChannel, ok := inputPeer.(*tg.InputPeerChannel)
			if ok {
				messagesClass, err = c.GetAPI().ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
					Channel: &tg.InputChannel{ChannelID: inputChannel.ChannelID, AccessHash: inputChannel.AccessHash},
					ID:      []tg.InputMessageClass{id},
				})
			} else {
				messagesClass, err = c.GetAPI().MessagesGetMessages(ctx, []tg.InputMessageClass{id})
			}
		} else {
			messagesClass, err = c.GetAPI().MessagesGetMessages(ctx, []tg.InputMessageClass{id})
		}

		if err != nil {
			return types.SingleMessageMsg{Err: err}
		}

		entities, err := shared.GetMessageAndUserClasses(messagesClass)
		if err != nil {
			return types.SingleMessageMsg{Err: err}
		}

		if len(entities.Messages) == 0 {
			return types.SingleMessageMsg{Err: errors.New("message not found")}
		}

		msg, ok := entities.Messages[0].(*tg.Message)
		if !ok {
			return types.SingleMessageMsg{Err: errors.New("unexpected message type")}
		}

		var formatted *types.FormattedMessage
		if peer.ChatType == types.GroupChat {
			formatted = shared.FormatGroupMessage(msg, peer.ID, entities.Users, entities.Chats, entities.Messages)
		} else if peer.ChatType == types.ChannelChat {
			var channel *types.ChannelInfo
			if id, err := strconv.ParseInt(peer.ID, 10, 64); err == nil {
				channel = getChannelFromClasses(entities.Chats, id)
			}
			formatted = shared.FormatMessage(msg, channel, entities.Messages)
		} else {
			var userInfo *types.UserInfo
			if id, err := strconv.ParseInt(peer.ID, 10, 64); err == nil {
				userInfo = getUserFromClasses(entities.Users, id)
			}
			formatted = shared.FormatMessage(msg, userInfo, entities.Messages)
		}
		formatted.PeerID = &peer.ID

		return types.SingleMessageMsg{Message: formatted}
	}
}

func (c *Client) GetLastMessage(ctx context.Context, peer types.Peer) tea.Cmd {
	return func() tea.Msg {
		messages, err := c.GetChatHistory(ctx, peer, 1, nil, nil)
		if err != nil {
			return types.SingleMessageMsg{Err: err}
		}
		if len(messages) == 0 {
			return types.SingleMessageMsg{Err: errors.New("no messages found")}
		}
		return types.SingleMessageMsg{Message: &messages[0]}
	}
}

func (c *Client) DownloadMedia(ctx context.Context, peerID string, msgID int, att types.MediaAttachment) tea.Cmd {
	return func() tea.Msg {
		if c == nil || c.Client == nil {
			return types.DownloadMediaCompleteMsg{
				MessageID: msgID,
				PeerID:    peerID,
				Err:       errors.New("client not initialized"),
			}
		}
		downloadCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()

		path, err := shared.DownloadMessageMedia(downloadCtx, c.Client.API(), peerID, msgID, &att)
		return types.DownloadMediaCompleteMsg{
			MessageID: msgID,
			PeerID:    peerID,
			LocalPath: path,
			Err:       err,
		}
	}
}

var (
	botCommandsCache   = make(map[string][]types.BotCommand)
	botCommandsCacheMu sync.RWMutex
)

// SetCachedBotCommands overrides cached bot commands (useful for testing).
func SetCachedBotCommands(peerID string, cmds []types.BotCommand) {
	botCommandsCacheMu.Lock()
	defer botCommandsCacheMu.Unlock()
	botCommandsCache[peerID] = cmds
}

// ClearCachedBotCommands clears the cached bot commands (useful for testing).
func ClearCachedBotCommands() {
	botCommandsCacheMu.Lock()
	defer botCommandsCacheMu.Unlock()
	botCommandsCache = make(map[string][]types.BotCommand)
}

// GetPeerBotCommands retrieves registered bot commands for a peer, utilizing in-memory cache.
func (c *Client) GetPeerBotCommands(ctx context.Context, peer types.Peer) tea.Cmd {
	return func() tea.Msg {
		commands, err := c.fetchPeerBotCommands(ctx, peer)
		return types.PeerBotCommandsMsg{
			PeerID:   peer.ID,
			Commands: commands,
			Err:      err,
		}
	}
}

func (c *Client) fetchPeerBotCommands(ctx context.Context, peer types.Peer) ([]types.BotCommand, error) {
	if peer.ID == "" {
		return nil, nil
	}

	botCommandsCacheMu.RLock()
	if cached, ok := botCommandsCache[peer.ID]; ok {
		botCommandsCacheMu.RUnlock()
		return cached, nil
	}
	botCommandsCacheMu.RUnlock()

	if c == nil || c.Client == nil {
		return nil, nil
	}

	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var commands []types.BotCommand
	var fetchErr error

	switch peer.ChatType {
	case types.UserChat, types.BotChat:
		userID, err := strconv.ParseInt(peer.ID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid user peer ID: %w", err)
		}
		var accessHash int64
		if peer.AccessHash != "" {
			accessHash, _ = strconv.ParseInt(peer.AccessHash, 10, 64)
		}
		res, err := c.GetAPI().UsersGetFullUser(callCtx, &tg.InputUser{
			UserID:     userID,
			AccessHash: accessHash,
		})
		if err != nil {
			fetchErr = err
		} else if res != nil {
			if bi, ok := res.FullUser.GetBotInfo(); ok {
				for _, cmd := range bi.Commands {
					commands = append(commands, types.BotCommand{
						Command:     cmd.Command,
						Description: cmd.Description,
					})
				}
			}
		}

	case types.ChannelChat, types.GroupChat:
		chatID, err := strconv.ParseInt(peer.ID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid chat/channel peer ID: %w", err)
		}
		if peer.ChatType == types.ChannelChat || peer.AccessHash != "" {
			var accessHash int64
			if peer.AccessHash != "" {
				accessHash, _ = strconv.ParseInt(peer.AccessHash, 10, 64)
			}
			res, err := c.GetAPI().ChannelsGetFullChannel(callCtx, &tg.InputChannel{
				ChannelID:  chatID,
				AccessHash: accessHash,
			})
			if err != nil {
				fetchErr = err
			} else if res != nil {
				if fullChannel, ok := res.FullChat.(*tg.ChannelFull); ok {
					for _, bi := range fullChannel.GetBotInfo() {
						for _, cmd := range bi.Commands {
							commands = append(commands, types.BotCommand{
								Command:     cmd.Command,
								Description: cmd.Description,
							})
						}
					}
				}
			}
		} else {
			res, err := c.GetAPI().MessagesGetFullChat(callCtx, chatID)
			if err != nil {
				fetchErr = err
			} else if res != nil {
				if fullChat, ok := res.FullChat.(*tg.ChatFull); ok {
					if bis, ok := fullChat.GetBotInfo(); ok {
						for _, bi := range bis {
							for _, cmd := range bi.Commands {
								commands = append(commands, types.BotCommand{
									Command:     cmd.Command,
									Description: cmd.Description,
								})
							}
						}
					}
				}
			}
		}
	}

	if fetchErr != nil {
		slog.Debug("failed to fetch bot commands for peer", "peerID", peer.ID, "err", fetchErr)
		return nil, fetchErr
	}

	seen := make(map[string]bool)
	var deduped []types.BotCommand
	for _, cmd := range commands {
		cmd.Command = strings.TrimPrefix(cmd.Command, "/")
		if !seen[cmd.Command] && cmd.Command != "" {
			seen[cmd.Command] = true
			deduped = append(deduped, cmd)
		}
	}

	botCommandsCacheMu.Lock()
	botCommandsCache[peer.ID] = deduped
	botCommandsCacheMu.Unlock()

	return deduped, nil
}

// CheckChatInvite verifies a chat invite link hash and returns chat preview metadata.
func (c *Client) CheckChatInvite(ctx context.Context, hash string) tea.Cmd {
	return func() tea.Msg {
		if c == nil || c.Client == nil || hash == "" {
			return types.CheckChatInviteMsg{
				Hash: hash,
				Err:  errors.New("invalid client or invite hash"),
			}
		}

		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()

		res, err := c.GetAPI().MessagesCheckChatInvite(callCtx, hash)
		if err != nil {
			return types.CheckChatInviteMsg{
				Hash: hash,
				Err:  err,
			}
		}

		switch inv := res.(type) {
		case *tg.ChatInviteAlready:
			var channelInfo *types.ChannelInfo
			switch ch := inv.Chat.(type) {
			case *tg.Channel:
				channelInfo = convertToChannelInfo(ch)
			case *tg.Chat:
				channelInfo = convertToChannelInfo(ch)
			}
			return types.CheckChatInviteMsg{
				Hash:          hash,
				AlreadyJoined: true,
				Chat:          channelInfo,
			}

		case *tg.ChatInvite:
			preview := &types.ChatInvitePreview{
				Hash:              hash,
				Title:             inv.Title,
				About:             inv.About,
				ParticipantsCount: inv.ParticipantsCount,
				IsChannel:         inv.Broadcast,
				IsGroup:           !inv.Broadcast,
				RequestNeeded:     inv.RequestNeeded,
				AlreadyJoined:     false,
			}
			return types.CheckChatInviteMsg{
				Hash:          hash,
				Preview:       preview,
				AlreadyJoined: false,
			}

		case *tg.ChatInvitePeek:
			var channelInfo *types.ChannelInfo
			switch ch := inv.Chat.(type) {
			case *tg.Channel:
				channelInfo = convertToChannelInfo(ch)
			case *tg.Chat:
				channelInfo = convertToChannelInfo(ch)
			}
			return types.CheckChatInviteMsg{
				Hash:          hash,
				AlreadyJoined: true,
				Chat:          channelInfo,
			}

		default:
			return types.CheckChatInviteMsg{
				Hash: hash,
				Err:  fmt.Errorf("unsupported chat invite response: %T", res),
			}
		}
	}
}

// ImportChatInvite imports a chat invite link to join a private chat/supergroup/channel.
func (c *Client) ImportChatInvite(ctx context.Context, hash string) tea.Cmd {
	return func() tea.Msg {
		if c == nil || c.Client == nil || hash == "" {
			return types.ImportChatInviteMsg{
				Hash: hash,
				Err:  errors.New("invalid client or invite hash"),
			}
		}

		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()

		res, err := c.GetAPI().MessagesImportChatInvite(callCtx, hash)
		if err != nil {
			return types.ImportChatInviteMsg{
				Hash: hash,
				Err:  err,
			}
		}

		var joinedChat *types.ChannelInfo
		switch r := res.(type) {
		case *tg.MessagesChatInviteJoinResultOk:
			joinedChat = extractChatFromUpdates(r.Updates)
		}

		return types.ImportChatInviteMsg{
			Hash: hash,
			Chat: joinedChat,
		}
	}
}

// JoinChannel joins a public channel or supergroup.
func (c *Client) JoinChannel(ctx context.Context, channelID, accessHash int64) tea.Cmd {
	return func() tea.Msg {
		if c == nil || c.Client == nil || channelID == 0 {
			return types.JoinChannelMsg{
				ChannelID: channelID,
				Err:       errors.New("invalid client or channel ID"),
			}
		}

		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()

		res, err := c.GetAPI().ChannelsJoinChannel(callCtx, &tg.ChannelsJoinChannelRequest{
			Channel: &tg.InputChannel{
				ChannelID:  channelID,
				AccessHash: accessHash,
			},
		})
		if err != nil {
			return types.JoinChannelMsg{
				ChannelID: channelID,
				Err:       err,
			}
		}

		var joinedChat *types.ChannelInfo
		switch r := res.(type) {
		case *tg.MessagesChatInviteJoinResultOk:
			joinedChat = extractChatFromUpdates(r.Updates)
		}

		return types.JoinChannelMsg{
			ChannelID: channelID,
			Chat:      joinedChat,
		}
	}
}

func extractChatFromUpdates(updates tg.UpdatesClass) *types.ChannelInfo {
	if updates == nil {
		return nil
	}
	var chats []tg.ChatClass
	switch u := updates.(type) {
	case *tg.Updates:
		chats = u.Chats
	case *tg.UpdatesCombined:
		chats = u.Chats
	}
	for _, chatClass := range chats {
		switch ch := chatClass.(type) {
		case *tg.Channel:
			return convertToChannelInfo(ch)
		case *tg.Chat:
			return convertToChannelInfo(ch)
		}
	}
	return nil
}

// GetDiscussionMessage fetches the associated discussion group message for a channel post.
func (c *Client) GetDiscussionMessage(ctx context.Context, channelID, accessHash int64, msgID int) tea.Cmd {
	return func() tea.Msg {
		if c == nil || c.Client == nil || channelID == 0 || msgID == 0 {
			return types.DiscussionMessageMsg{
				MessageID: msgID,
				Err:       errors.New("invalid client, channel ID, or message ID"),
			}
		}

		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()

		req := &tg.MessagesGetDiscussionMessageRequest{
			Peer: &tg.InputPeerChannel{
				ChannelID:  channelID,
				AccessHash: accessHash,
			},
			MsgID: msgID,
		}

		res, err := c.GetAPI().MessagesGetDiscussionMessage(callCtx, req)
		if err != nil {
			// Try fallback to MessagesGetReplies directly on the channel
			repliesReq := &tg.MessagesGetRepliesRequest{
				Peer: &tg.InputPeerChannel{
					ChannelID:  channelID,
					AccessHash: accessHash,
				},
				MsgID: msgID,
				Limit: 100,
			}
			repliesRes, repliesErr := c.GetAPI().MessagesGetReplies(callCtx, repliesReq)
			if repliesErr != nil {
				return types.DiscussionMessageMsg{
					MessageID: msgID,
					Err:       err,
				}
			}
			var formattedComments []types.FormattedMessage
			if mod, ok := repliesRes.AsModified(); ok {
				for _, msgClass := range mod.GetMessages() {
					if tgMsg, ok := msgClass.(*tg.Message); ok {
						if tgMsg.ID == msgID {
							continue
						}
						fmtMsg := shared.FormatGroupMessage(tgMsg, strconv.FormatInt(channelID, 10), mod.GetUsers(), mod.GetChats(), mod.GetMessages())
						if fmtMsg != nil {
							formattedComments = append(formattedComments, *fmtMsg)
						}
					}
				}
			}
			for i, j := 0, len(formattedComments)-1; i < j; i, j = i+1, j-1 {
				formattedComments[i], formattedComments[j] = formattedComments[j], formattedComments[i]
			}
			return types.DiscussionMessageMsg{
				Chat:      nil,
				MessageID: msgID,
				TopMsgID:  msgID,
				Comments:  formattedComments,
			}
		}

		var discChat *types.ChannelInfo
		for _, chatClass := range res.Chats {
			switch ch := chatClass.(type) {
			case *tg.Channel:
				discChat = convertToChannelInfo(ch)
			case *tg.Chat:
				discChat = convertToChannelInfo(ch)
			}
			if discChat != nil {
				break
			}
		}

		var rootMsgID int
		for _, msgClass := range res.Messages {
			if tgMsg, ok := msgClass.(*tg.Message); ok {
				if rootMsgID == 0 || tgMsg.ID < rootMsgID {
					rootMsgID = tgMsg.ID
				}
			}
		}
		topMsgID := rootMsgID

		// Fetch thread replies via MessagesGetReplies
		var repliesRes tg.MessagesMessagesClass
		repliesReq := &tg.MessagesGetRepliesRequest{
			Peer: &tg.InputPeerChannel{
				ChannelID:  channelID,
				AccessHash: accessHash,
			},
			MsgID: msgID,
			Limit: 100,
		}
		repliesRes, _ = c.GetAPI().MessagesGetReplies(callCtx, repliesReq)

		// If channel peer returned no replies and discussion group is linked, attempt with discussion chat peer
		if repliesRes == nil && discChat != nil && rootMsgID > 0 {
			discChanID, _ := strconv.ParseInt(discChat.ID, 10, 64)
			discAccessHash, _ := strconv.ParseInt(discChat.AccessHash, 10, 64)
			if discChanID != 0 {
				discRepliesReq := &tg.MessagesGetRepliesRequest{
					Peer: &tg.InputPeerChannel{
						ChannelID:  discChanID,
						AccessHash: discAccessHash,
					},
					MsgID: rootMsgID,
					Limit: 100,
				}
				repliesRes, _ = c.GetAPI().MessagesGetReplies(callCtx, discRepliesReq)
			}
		}

		var rawCommentMessages []tg.MessageClass
		allUsers := res.Users
		allChats := res.Chats

		if repliesRes != nil {
			if mod, ok := repliesRes.AsModified(); ok {
				rawCommentMessages = mod.GetMessages()
				allUsers = append(allUsers, mod.GetUsers()...)
				allChats = append(allChats, mod.GetChats()...)
			}
		}

		// Fall back to res.Messages if no replies were returned from MessagesGetReplies
		if len(rawCommentMessages) == 0 {
			rawCommentMessages = res.Messages
		}

		var formattedComments []types.FormattedMessage
		var groupIDStr string
		if discChat != nil {
			groupIDStr = discChat.ID
		}

		seenIDs := make(map[int]bool)
		for _, msgClass := range rawCommentMessages {
			if tgMsg, ok := msgClass.(*tg.Message); ok {
				if seenIDs[tgMsg.ID] {
					continue
				}
				seenIDs[tgMsg.ID] = true

				// Skip the thread root message (forwarded post from channel into the discussion group)
				if rootMsgID > 0 && tgMsg.ID == rootMsgID {
					_, hasFwd := tgMsg.GetFwdFrom()
					if len(rawCommentMessages) > 1 || hasFwd || tgMsg.ReplyTo == nil {
						continue
					}
				}
				if tgMsg.ID == msgID && discChat == nil {
					continue
				}

				fmtMsg := shared.FormatGroupMessage(tgMsg, groupIDStr, allUsers, allChats, rawCommentMessages)
				if fmtMsg != nil {
					formattedComments = append(formattedComments, *fmtMsg)
				}
			}
		}

		// Reverse so comments are in chronological order (oldest to newest)
		for i, j := 0, len(formattedComments)-1; i < j; i, j = i+1, j-1 {
			formattedComments[i], formattedComments[j] = formattedComments[j], formattedComments[i]
		}

		return types.DiscussionMessageMsg{
			Chat:      discChat,
			MaxID:     res.MaxID,
			MessageID: msgID,
			TopMsgID:  topMsgID,
			Comments:  formattedComments,
		}
	}
}
