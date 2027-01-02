package client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"syscall"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/kumneger0/cligram/internal/telegram/types"
	"golang.org/x/term"
	"rsc.io/qr"
)

var phoneNonDigitRe = regexp.MustCompile(`\D`)

func normalizePhone(phone string) string {
	return phoneNonDigitRe.ReplaceAllString(phone, "")
}

// FormatSentCodeMessage returns a user-facing description of where Telegram delivered the login code.
func FormatSentCodeMessage(sentCode *tg.AuthSentCode) string {
	if sentCode == nil || sentCode.Type == nil {
		return "📲 Telegram sent a login code."
	}

	switch t := sentCode.Type.(type) {
	case *tg.AuthSentCodeTypeApp:
		return "📲 A login code has been sent to your Telegram app (check the official Telegram service chat on another logged-in device)."
	case *tg.AuthSentCodeTypeSMS, *tg.AuthSentCodeTypeSMSWord, *tg.AuthSentCodeTypeSMSPhrase:
		return "📱 A login code has been sent via SMS."
	case *tg.AuthSentCodeTypeCall:
		return "📞 Telegram is calling you to dictate the login code."
	case *tg.AuthSentCodeTypeFlashCall:
		return "📞 Telegram is placing a flash call to verify your number."
	case *tg.AuthSentCodeTypeMissedCall:
		return "📞 Telegram is placing a missed call to verify your number."
	case *tg.AuthSentCodeTypeEmailCode:
		return fmt.Sprintf("📧 A login code has been sent to your email (%s).", t.EmailPattern)
	case *tg.AuthSentCodeTypeSetUpEmailRequired:
		return "📧 Telegram requires setting up a login email in an official Telegram app before logging in here."
	case *tg.AuthSentCodeTypeFragmentSMS:
		return fmt.Sprintf("🔑 A login code has been sent via Fragment (%s).", t.URL)
	case *tg.AuthSentCodeTypeFirebaseSMS:
		return "⚠️  Telegram requested Firebase/mobile app verification (SMS cannot be delivered to a CLI client). Log in on an official Telegram app first so Telegram can send an in-app code."
	default:
		return fmt.Sprintf("📲 Telegram sent a login code (delivery type: %T).", sentCode.Type)
	}
}

func (c *Client) Auth(ctx context.Context, accountsOnDeviceInfo []types.AccountsOnDeviceInfo) error {
	authFlow := &authFlow{}

	flow := auth.NewFlow(
		authFlow,
		auth.SendCodeOptions{},
	)

	authStatus, err := c.Client.Auth().Status(ctx)
	if err != nil {
		return types.NewAuthError(fmt.Errorf("failed to check auth status: %w", err))
	}

	if authStatus.Authorized {
		return nil
	}

	fmt.Println("Choose login method:")
	fmt.Println("  1) QR code (recommended — scan from your Telegram mobile app)")
	fmt.Println("  2) Phone number")
	fmt.Print("Enter choice [1]: ")
	choiceInput, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	choice := strings.TrimSpace(choiceInput)

	if choice == "" || choice == "1" {
		needPassword, err := c.authWithQR(ctx)
		if err != nil {
			return err
		}
		if !needPassword {
			return nil
		}
		return c.authWithPassword(ctx, flow)
	}

	var phoneNumber string
	var authSentCode *tg.AuthSentCode

	for {
		phoneNumber, err = flow.Auth.Phone(ctx)
		if err != nil {
			fmt.Println("⚠️  Invalid phone number. Please try again (example: +14155552671).")
			continue
		}

		var isAlreadyExist bool

		for _, accountInfo := range accountsOnDeviceInfo {
			storedNumber := normalizePhone(accountInfo.PhoneNumber)
			inputNumber := normalizePhone(phoneNumber)

			if storedNumber == inputNumber {
				isAlreadyExist = true
				break
			}
		}

		if isAlreadyExist {
			fmt.Println("There is account using this phone number on this device already please try new number")
			continue
		}

		authSentCodeClass, err := c.Client.Auth().SendCode(ctx, phoneNumber, auth.SendCodeOptions{})
		if err != nil {
			slog.Error("failed to send auth code", "error", err)
			fmt.Printf("⚠️  Could not send code: %v\nPlease check your number and try again.\n", err)
			continue
		}

		authCode, ok := authSentCodeClass.(*tg.AuthSentCode)
		if !ok {
			slog.Error("unexpected SendCode response type", "type", fmt.Sprintf("%T", authSentCodeClass))
			return types.NewAuthError(fmt.Errorf("unexpected response from Telegram while sending code (%T)", authSentCodeClass))
		}

		nextType, hasNext := authCode.GetNextType()
		slog.Info("auth code sent",
			"type", fmt.Sprintf("%T", authCode.Type),
			"has_next_type", hasNext,
			"next_type", fmt.Sprintf("%T", nextType),
			"timeout", authCode.Timeout,
		)

		authSentCode = authCode
		fmt.Println(FormatSentCodeMessage(authCode))
		if hasNext {
			fmt.Printf("ℹ️  If you don't receive the code, type 'resend' to request it via the next method (%T).\n", nextType)
		}
		break
	}

	for {
		code, err := flow.Auth.Code(ctx, authSentCode)
		if err != nil {
			fmt.Println("⚠️  Invalid input. Please enter the code you received.")
			continue
		}

		if strings.EqualFold(code, "resend") {
			resentClass, resendErr := c.Client.Auth().ResendCode(ctx, phoneNumber, authSentCode.PhoneCodeHash)
			if resendErr != nil {
				slog.Error("failed to resend auth code", "error", resendErr)
				fmt.Printf("⚠️  Could not resend code: %v\n", resendErr)
				continue
			}
			resentCode, ok := resentClass.(*tg.AuthSentCode)
			if !ok {
				slog.Error("unexpected ResendCode response type", "type", fmt.Sprintf("%T", resentClass))
				fmt.Printf("⚠️  Unexpected response while resending code (%T).\n", resentClass)
				continue
			}
			nextType, hasNext := resentCode.GetNextType()
			slog.Info("auth code resent",
				"type", fmt.Sprintf("%T", resentCode.Type),
				"has_next_type", hasNext,
				"next_type", fmt.Sprintf("%T", nextType),
				"timeout", resentCode.Timeout,
			)
			authSentCode = resentCode
			fmt.Println(FormatSentCodeMessage(resentCode))
			continue
		}

		authAuthorization, err := c.Client.Auth().SignIn(ctx, phoneNumber, code, authSentCode.PhoneCodeHash)
		if err != nil {
			if errors.Is(err, auth.ErrPasswordAuthNeeded) {
				fmt.Println("🔐 This account has 2FA enabled. Please enter your password.")
				break
			}
			slog.Error("failed to sign in with code", "error", err)
			fmt.Printf("❌ Sign-in failed: %v. Please try again.\n", err)
			continue
		}

		if authAuthorization != nil {
			fmt.Println("✅ Successfully logged in!")
			return nil
		}
	}

	return c.authWithPassword(ctx, flow)
}

func (c *Client) authWithQR(ctx context.Context) (needPassword bool, err error) {
	loggedIn := c.loginToken
	if loggedIn == nil {
		loggedIn = make(chan struct{})
	}

	qrClient := c.Client.QR()
	_, err = qrClient.Auth(ctx, loggedIn, func(_ context.Context, token qrlogin.Token) error {
		rendered, renderErr := RenderQRCode(token.URL())
		if renderErr != nil {
			return renderErr
		}
		fmt.Println("\n📱 Scan this QR code in your Telegram mobile app:")
		fmt.Println("   Settings → Devices → Link Desktop Device")
		fmt.Println(rendered)
		fmt.Printf("Or open: %s\nWaiting for scan...\n", token.URL())
		return nil
	})
	if err != nil {
		if tgerr.Is(err, "SESSION_PASSWORD_NEEDED") {
			fmt.Println("🔐 This account has 2FA enabled. Please enter your password.")
			return true, nil
		}
		slog.Error("QR login failed", "error", err)
		return false, types.NewAuthError(fmt.Errorf("QR login failed: %w", err))
	}

	fmt.Println("✅ Successfully logged in via QR code!")
	return false, nil
}

func (c *Client) authWithPassword(ctx context.Context, flow auth.Flow) error {
	for {
		password, err := flow.Auth.Password(ctx)
		if err != nil {
			fmt.Println("⚠️  Failed to read password. Please try again.")
			continue
		}

		authorization, err := c.Client.Auth().Password(ctx, password)
		if err != nil {
			if errors.Is(err, auth.ErrPasswordInvalid) {
				fmt.Println("❌ Wrong password. Please try again carefully.")
				continue
			}
			if errors.Is(err, auth.ErrPasswordNotProvided) {
				fmt.Println("⚠️  Password required. Please enter your Telegram 2FA password.")
				continue
			}
			return types.NewAuthError(fmt.Errorf("failed to authenticate with password: %w", err))
		}

		if authorization != nil {
			fmt.Println("✅ Successfully logged in with password!")
			return nil
		}
	}
}

// RenderQRCode renders a compact, scannable black-on-white Unicode half-block QR code for terminal display.
func RenderQRCode(content string) (string, error) {
	code, err := qr.Encode(content, qr.L)
	if err != nil {
		return "", fmt.Errorf("failed to encode QR code: %w", err)
	}

	const quietZone = 2
	size := code.Size
	total := size + quietZone*2

	isBlack := func(x, y int) bool {
		mx, my := x-quietZone, y-quietZone
		if mx < 0 || my < 0 || mx >= size || my >= size {
			return false
		}
		return code.Black(mx, my)
	}

	var sb strings.Builder
	for y := 0; y < total; y += 2 {
		sb.WriteString("\033[30;47m")
		for x := range total {
			top := isBlack(x, y)
			bottom := y+1 < total && isBlack(x, y+1)
			switch {
			case top && bottom:
				sb.WriteString("█")
			case top && !bottom:
				sb.WriteString("▀")
			case !top && bottom:
				sb.WriteString("▄")
			default:
				sb.WriteString(" ")
			}
		}
		sb.WriteString("\033[0m\n")
	}
	return sb.String(), nil
}

type authFlow struct{}

func (a *authFlow) Phone(_ context.Context) (string, error) {
	fmt.Print("Enter your phone number: ")
	phoneInput, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(phoneInput), nil
}

func (a *authFlow) Code(_ context.Context, sentCode *tg.AuthSentCode) (string, error) {
	fmt.Print("Enter the code you received: ")
	code, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(code), nil
}

func (a *authFlow) Password(_ context.Context) (string, error) {
	fmt.Print("Enter 2FA password: ")
	b, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Println()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// we won't use this function telegram doesn't allow us to sign up from unnoficial clients but the gotd/td
// but auth.NewFlow function requires to implent this method so let's keeps it
func (a *authFlow) SignUp(_ context.Context) (auth.UserInfo, error) {
	fmt.Print("Enter first name: ")
	first, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	fmt.Print("Enter last name: ")
	last, _ := bufio.NewReader(os.Stdin).ReadString('\n')

	return auth.UserInfo{
		FirstName: strings.TrimSpace(first),
		LastName:  strings.TrimSpace(last),
	}, nil
}

func (a *authFlow) AcceptTermsOfService(context.Context, tg.HelpTermsOfService) error {
	return nil
}
