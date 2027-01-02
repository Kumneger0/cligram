package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/kumneger0/cligram/internal/telegram/client"
	"github.com/kumneger0/cligram/internal/telegram/shared"
	"github.com/kumneger0/cligram/internal/telegram/types"
)

type AuthSession struct {
	Client     *client.Client
	AccountDir string
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
}

var (
	StartAuthSessionHook func(accountDir string) (*AuthSession, error)
	SendAuthCodeHook     func(session *AuthSession, phone string) tea.Cmd
	SignInCodeHook       func(session *AuthSession, phone, code, phoneCodeHash string) tea.Cmd
	AuthPasswordHook     func(session *AuthSession, password string) tea.Cmd
	StartQRAuthHook      func(session *AuthSession) tea.Cmd
	WaitQRScanHook       func(session *AuthSession) tea.Cmd
)

func StartAuthSession(accountDir string) (*AuthSession, error) {
	if StartAuthSessionHook != nil {
		return StartAuthSessionHook(accountDir)
	}

	apiID, apiHash := GetAPICredentials()
	if apiID == "" || apiHash == "" {
		return nil, errors.New("telegram API credentials not initialized")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cligram, err := NewClient(ctx, nil, apiID, apiHash, accountDir)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to create client for auth: %w", err)
	}

	session := &AuthSession{
		Client:     cligram,
		AccountDir: accountDir,
		ctx:        ctx,
		cancel:     cancel,
	}

	connected := make(chan struct{})
	errCh := make(chan error, 1)

	go func() {
		err := cligram.Client.Run(ctx, func(cCtx context.Context) error {
			close(connected)
			<-cCtx.Done()
			return cCtx.Err()
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Debug("auth session run finished", "error", err)
			errCh <- err
		}
	}()

	select {
	case <-connected:
		return session, nil
	case err := <-errCh:
		cancel()
		return nil, fmt.Errorf("auth connection failed: %w", err)
	case <-time.After(15 * time.Second):
		cancel()
		return nil, errors.New("auth connection timed out")
	}
}

func CancelAuthSession(session *AuthSession) {
	if session == nil {
		return
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.cancel != nil {
		session.cancel()
		session.cancel = nil
	}
}

func SendAuthCodeCmd(session *AuthSession, phone string) tea.Cmd {
	if SendAuthCodeHook != nil {
		return SendAuthCodeHook(session, phone)
	}

	return func() tea.Msg {
		if session == nil || session.Client == nil {
			return types.AuthCodeSentMsg{Err: errors.New("invalid auth session")}
		}

		sentCodeClass, err := session.Client.Client.Auth().SendCode(session.ctx, phone, auth.SendCodeOptions{})
		if err != nil {
			slog.Error("failed to send auth code in wizard", "error", err)
			return types.AuthCodeSentMsg{Err: err}
		}

		authCode, ok := sentCodeClass.(*tg.AuthSentCode)
		if !ok {
			slog.Error("unexpected SendCode response type in wizard", "type", fmt.Sprintf("%T", sentCodeClass))
			return types.AuthCodeSentMsg{Err: errors.New("unexpected response from Telegram while sending code")}
		}

		nextType, hasNext := authCode.GetNextType()
		slog.Info("auth code sent in wizard",
			"type", fmt.Sprintf("%T", authCode.Type),
			"has_next_type", hasNext,
			"next_type", fmt.Sprintf("%T", nextType),
			"timeout", authCode.Timeout,
		)

		return types.AuthCodeSentMsg{
			PhoneCodeHash:   authCode.PhoneCodeHash,
			DeliveryMessage: client.FormatSentCodeMessage(authCode),
			Err:             nil,
		}
	}
}

func SignInCodeCmd(session *AuthSession, phone, code, phoneCodeHash string) tea.Cmd {
	if SignInCodeHook != nil {
		return SignInCodeHook(session, phone, code, phoneCodeHash)
	}

	return func() tea.Msg {
		if session == nil || session.Client == nil {
			return types.AuthSignInMsg{Err: errors.New("invalid auth session")}
		}

		authAuthorization, err := session.Client.Client.Auth().SignIn(session.ctx, phone, code, phoneCodeHash)
		if err != nil {
			if errors.Is(err, auth.ErrPasswordAuthNeeded) {
				return types.AuthSignInMsg{
					PasswordNeeded: true,
					Err:            nil,
				}
			}
			return types.AuthSignInMsg{Err: err}
		}

		if authAuthorization != nil {
			self, err := session.Client.Client.Self(session.ctx)
			var userInfo *types.UserInfo
			if err == nil && self != nil {
				userInfo = shared.ConvertTGUserToUserInfo(self)
				_ = SaveAccountMetadata(session.AccountDir, types.AccountsOnDeviceInfo{
					AccountName: self.FirstName,
					PhoneNumber: self.Phone,
					Path:        session.AccountDir,
				})
			}
			return types.AuthSignInMsg{
				PasswordNeeded: false,
				User:           userInfo,
				Err:            nil,
			}
		}

		return types.AuthSignInMsg{Err: errors.New("sign in failed with no authorization response")}
	}
}

func AuthPasswordCmd(session *AuthSession, password string) tea.Cmd {
	if AuthPasswordHook != nil {
		return AuthPasswordHook(session, password)
	}

	return func() tea.Msg {
		if session == nil || session.Client == nil {
			return types.AuthPasswordMsg{Err: errors.New("invalid auth session")}
		}

		authorization, err := session.Client.Client.Auth().Password(session.ctx, password)
		if err != nil {
			return types.AuthPasswordMsg{Err: err}
		}

		if authorization != nil {
			self, err := session.Client.Client.Self(session.ctx)
			var userInfo *types.UserInfo
			if err == nil && self != nil {
				userInfo = shared.ConvertTGUserToUserInfo(self)
				_ = SaveAccountMetadata(session.AccountDir, types.AccountsOnDeviceInfo{
					AccountName: self.FirstName,
					PhoneNumber: self.Phone,
					Path:        session.AccountDir,
				})
			}
			return types.AuthPasswordMsg{
				User: userInfo,
				Err:  nil,
			}
		}

		return types.AuthPasswordMsg{Err: errors.New("password authentication failed")}
	}
}

func StartQRAuthCmd(session *AuthSession) tea.Cmd {
	if StartQRAuthHook != nil {
		return StartQRAuthHook(session)
	}

	return func() tea.Msg {
		if session == nil || session.Client == nil {
			return types.AuthQRTokenMsg{Err: errors.New("invalid auth session")}
		}
		return exportQRToken(session)
	}
}

func WaitQRScanCmd(session *AuthSession) tea.Cmd {
	if WaitQRScanHook != nil {
		return WaitQRScanHook(session)
	}

	return func() tea.Msg {
		if session == nil || session.Client == nil {
			return types.AuthQRTokenMsg{Err: errors.New("invalid auth session")}
		}

		loggedIn := session.Client.LoginToken()
		if loggedIn == nil {
			loggedIn = make(chan struct{})
		}

		select {
		case <-session.ctx.Done():
			return types.AuthQRTokenMsg{Err: session.ctx.Err()}
		case <-loggedIn:
			return importQRToken(session)
		case <-time.After(25 * time.Second):
			return exportQRToken(session)
		}
	}
}

func exportQRToken(session *AuthSession) types.AuthQRTokenMsg {
	res, err := session.Client.Client.QR().ExportResult(session.ctx)
	if err != nil {
		if tgerr.Is(err, "SESSION_PASSWORD_NEEDED") {
			return types.AuthQRTokenMsg{PasswordNeeded: true}
		}
		slog.Error("failed to export QR login token", "error", err)
		return types.AuthQRTokenMsg{Err: err}
	}

	if res.Authorization != nil {
		return finalizeQRAuth(session)
	}
	if res.MigrateTo != nil {
		return importQRToken(session)
	}

	rendered, err := client.RenderQRCode(res.Token.URL())
	if err != nil {
		return types.AuthQRTokenMsg{Err: err}
	}
	return types.AuthQRTokenMsg{
		RenderedQR: rendered,
		URL:        res.Token.URL(),
	}
}

func importQRToken(session *AuthSession) types.AuthQRTokenMsg {
	_, err := session.Client.Client.QR().Import(session.ctx)
	if err != nil {
		if tgerr.Is(err, "SESSION_PASSWORD_NEEDED") {
			return types.AuthQRTokenMsg{PasswordNeeded: true}
		}
		slog.Error("failed to import QR login token", "error", err)
		return types.AuthQRTokenMsg{Err: err}
	}
	return finalizeQRAuth(session)
}

func finalizeQRAuth(session *AuthSession) types.AuthQRTokenMsg {
	self, err := session.Client.Client.Self(session.ctx)
	var userInfo *types.UserInfo
	if err == nil && self != nil {
		userInfo = shared.ConvertTGUserToUserInfo(self)
		_ = SaveAccountMetadata(session.AccountDir, types.AccountsOnDeviceInfo{
			AccountName: self.FirstName,
			PhoneNumber: self.Phone,
			Path:        session.AccountDir,
		})
	}
	return types.AuthQRTokenMsg{User: userInfo}
}
