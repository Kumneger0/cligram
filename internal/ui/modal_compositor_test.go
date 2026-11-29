package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/gotd/td/tg"
	"github.com/kumneger0/cligram/internal/telegram/types"
	overlay "github.com/rmhubbert/bubbletea-overlay"
)

type dummyModel struct {
	text string
}

func (d dummyModel) Init() tea.Cmd { return nil }
func (d dummyModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if s, ok := msg.(string); ok {
		d.text = s
	}
	return d, nil
}

func (d dummyModel) View() string {
	pad := func(s string) string {
		if len(s) < 80 {
			return s + strings.Repeat(" ", 80-len(s))
		}
		return s
	}
	lines := make([]string, 24)
	for i := range 23 {
		lines[i] = pad(fmt.Sprintf("line %d", i+1))
	}
	lines[23] = pad("Footer: " + d.text)
	return strings.Join(lines, "\n")
}

type dummyModal struct {
	text string
}

func (d dummyModal) Init() tea.Cmd                           { return nil }
func (d dummyModal) Update(msg tea.Msg) (tea.Model, tea.Cmd) { return d, nil }
func (d dummyModal) View() string                            { return d.text }

func TestManager_ModalView_CompositesLiveBackground(t *testing.T) {
	bg1 := dummyModel{text: "INITIAL_BG_CHAT_WINDOW"}
	fg := dummyModal{text: "┌────────────┐\n│[MODAL_BOX] │\n└────────────┘"}

	mgr := Manager{
		State:        ModalView,
		WindowWidth:  80,
		WindowHeight: 24,
		Foreground:   fg,
		Background:   bg1,
		Overlay: overlay.New(
			fg,
			bg1,
			overlay.Center,
			overlay.Center,
			0,
			0,
		),
	}

	// Update background model while in ModalView (e.g. background chat receives update)
	mgr.Background = dummyModel{text: "LIVE_BG_UPDATED_CHAT"}

	// When Manager.View() is called, it MUST reflect the updated background state, not INITIAL_BG!
	view := mgr.View()
	if strings.Contains(view, "INITIAL_BG") {
		t.Errorf("stale background bug: view still contains INITIAL_BG:\n%s", view)
	}
	if !strings.Contains(view, "LIVE_BG_UPDATED_CHAT") {
		t.Errorf("expected view to contain LIVE_BG_UPDATED_CHAT from updated background, got:\n%s", view)
	}
	if !strings.Contains(view, "[MODAL_BOX]") {
		t.Errorf("expected view to contain [MODAL_BOX], got:\n%s", view)
	}
}

func TestForeground_SearchCommandPalette_DirectArrowAndEnter(t *testing.T) {
	fg := &Foreground{}
	// Send WindowSizeMsg to initialize input and search list
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	// Open search modal
	fgModel, _ = fg.Update(OpenModalMsg{ModalMode: ModalModeSearch})
	fg = fgModel.(*Foreground)

	if fg.focusedOn != SEARCH {
		t.Fatalf("expected focusedOn to be SEARCH initially, got %v", fg.focusedOn)
	}

	// Populate search results
	results := []types.UserInfo{
		{FirstName: "Alice", PeerID: "101"},
		{FirstName: "Bob", PeerID: "102"},
	}
	fgModel, _ = fg.Update(types.SearchUsersMsg{Response: &results})
	fg = fgModel.(*Foreground)

	if len(fg.searchResultCombined.Items()) != 2 {
		t.Fatalf("expected 2 search results, got %d", len(fg.searchResultCombined.Items()))
	}
	if fg.searchResultCombined.Index() != 0 {
		t.Fatalf("expected initial index 0, got %d", fg.searchResultCombined.Index())
	}

	// Press Down arrow while input is focused (WITHOUT pressing Tab)
	fgModel, _ = fg.Update(tea.KeyMsg{Type: tea.KeyDown})
	fg = fgModel.(*Foreground)

	if fg.searchResultCombined.Index() != 1 {
		t.Errorf("expected Down arrow to move list selection to index 1 without needing Tab, got %d", fg.searchResultCombined.Index())
	}

	// Press Enter while input is focused
	fgModel, cmd := fg.Update(tea.KeyMsg{Type: tea.KeyEnter})
	fg = fgModel.(*Foreground)

	if cmd == nil {
		t.Fatalf("expected Enter to trigger command to select user and close modal, got nil cmd")
	}

	// Execute cmd batch to verify CloseOverlay and SelectSearchedUserResult are emitted
	batchMsg := cmd()
	if batchMsg == nil {
		t.Fatalf("expected non-nil batch message from cmd")
	}
}

func TestForeground_SearchCommandPalette_Rendering(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)
	fgModel, _ = fg.Update(OpenModalMsg{ModalMode: ModalModeSearch})
	fg = fgModel.(*Foreground)

	results := []types.UserInfo{
		{FirstName: "Alice", PeerID: "101"},
		{FirstName: "HelperBot", PeerID: "102", IsBot: true},
	}
	fgModel, _ = fg.Update(types.SearchUsersMsg{Response: &results})
	fg = fgModel.(*Foreground)

	view := fg.View()

	// Verify Command Palette elements
	if !strings.Contains(view, "Search") {
		t.Errorf("expected view to contain Search header, got:\n%s", view)
	}
	// Verify entity badges
	if !strings.Contains(view, "👤") {
		t.Errorf("expected view to contain user icon 👤, got:\n%s", view)
	}
	if !strings.Contains(view, "🤖") {
		t.Errorf("expected view to contain bot icon 🤖, got:\n%s", view)
	}
	// Verify footer keyboard hints
	if !strings.Contains(view, "Navigate") || !strings.Contains(view, "Select") || !strings.Contains(view, "Close") {
		t.Errorf("expected view to contain footer hotkey hints [Navigate, Select, Close], got:\n%s", view)
	}
}

func TestForeground_ForwardQuickPicker_AllDialogTypes(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	users := []list.Item{
		types.UserInfo{FirstName: "Alice", PeerID: "101"},
	}
	bots := []list.Item{
		types.UserInfo{FirstName: "HelperBot", PeerID: "102", IsBot: true},
	}
	channels := []list.Item{
		types.ChannelInfo{ChannelTitle: "News Channel", ID: "201", IsBroadcast: true},
	}
	groups := []list.Item{
		types.ChannelInfo{ChannelTitle: "Golang Group", ID: "301", IsBroadcast: false},
	}

	uList := list.New(users, list.NewDefaultDelegate(), 10, 10)
	bList := list.New(bots, list.NewDefaultDelegate(), 10, 10)
	cList := list.New(channels, list.NewDefaultDelegate(), 10, 10)
	gList := list.New(groups, list.NewDefaultDelegate(), 10, 10)

	sampleMsg := types.FormattedMessage{ID: 999, Content: "Hello world"}
	fromPeer := list.Item(types.UserInfo{FirstName: "Me", PeerID: "99"})

	fgModel, _ = fg.Update(OpenModalMsg{
		ModalMode:    ModalModeForwardMessage,
		UsersList:    &uList,
		BotsList:     &bList,
		ChannelsList: &cList,
		GroupsList:   &gList,
		Message:      &sampleMsg,
		FromPeer:     &fromPeer,
	})
	fg = fgModel.(*Foreground)

	if len(fg.allForwardDestinations) != 4 {
		t.Fatalf("expected 4 forward destinations, got %d", len(fg.allForwardDestinations))
	}

	view := fg.View()
	if !strings.Contains(view, "Forward Message") {
		t.Errorf("expected view to contain Forward Message header, got:\n%s", view)
	}
	if !strings.Contains(view, "👤") || !strings.Contains(view, "Alice") {
		t.Errorf("expected user badge and name in forward view, got:\n%s", view)
	}
	if !strings.Contains(view, "🤖") || !strings.Contains(view, "HelperBot") {
		t.Errorf("expected bot badge and name in forward view, got:\n%s", view)
	}
	if !strings.Contains(view, "📢") || !strings.Contains(view, "News Channel") {
		t.Errorf("expected channel badge and name in forward view, got:\n%s", view)
	}
	if !strings.Contains(view, "👥") || !strings.Contains(view, "Golang Group") {
		t.Errorf("expected group badge and name in forward view, got:\n%s", view)
	}
	if !strings.Contains(view, "Navigate") || !strings.Contains(view, "Forward") || !strings.Contains(view, "Cancel") {
		t.Errorf("expected footer hints [Navigate, Forward, Cancel], got:\n%s", view)
	}
}

func TestForeground_ForwardQuickPicker_InstantFiltering(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	users := []list.Item{
		types.UserInfo{FirstName: "Alice", PeerID: "101"},
		types.UserInfo{FirstName: "Bob", PeerID: "102"},
	}
	channels := []list.Item{
		types.ChannelInfo{ChannelTitle: "Golang Group", ID: "301"},
	}
	uList := list.New(users, list.NewDefaultDelegate(), 10, 10)
	cList := list.New(channels, list.NewDefaultDelegate(), 10, 10)

	sampleMsg := types.FormattedMessage{ID: 999, Content: "Hello world"}
	fromPeer := list.Item(types.UserInfo{FirstName: "Me", PeerID: "99"})

	fgModel, _ = fg.Update(OpenModalMsg{
		ModalMode:    ModalModeForwardMessage,
		UsersList:    &uList,
		ChannelsList: &cList,
		Message:      &sampleMsg,
		FromPeer:     &fromPeer,
	})
	fg = fgModel.(*Foreground)

	// Filter by typing 'g' then 'o'
	fgModel, _ = fg.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	fgModel, _ = fgModel.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	fg = fgModel.(*Foreground)

	if len(fg.forwardDestinations.Items()) != 1 {
		t.Fatalf("expected 1 filtered item for query 'Go', got %d", len(fg.forwardDestinations.Items()))
	}
	firstItem := fg.forwardDestinations.Items()[0].(ForwardDestinationItem)
	if firstItem.Name != "Golang Group" {
		t.Errorf("expected filtered item to be Golang Group, got %s", firstItem.Name)
	}

	// Press Enter to forward
	fgModel, cmd := fg.Update(tea.KeyMsg{Type: tea.KeyEnter})
	fg = fgModel.(*Foreground)

	if cmd == nil {
		t.Fatalf("expected non-nil cmd on Enter")
	}
	batchMsg := cmd()
	if batchMsg == nil {
		t.Fatalf("expected non-nil batch msg on Enter")
	}
}

func TestManager_SearchAllowsTypingQ(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)
	fgModel, _ = fg.Update(OpenModalMsg{ModalMode: ModalModeSearch})
	fg = fgModel.(*Foreground)

	bg := dummyModel{text: "Background"}
	mgr := Manager{
		State:        ModalView,
		WindowWidth:  80,
		WindowHeight: 24,
		Foreground:   fg,
		Background:   bg,
	}

	// Typing 'q' in ModalView must NOT close modal or quit app
	mgrModel, _ := mgr.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	mgr = mgrModel.(Manager)

	if mgr.State != ModalView {
		t.Errorf("expected Manager state to remain ModalView after typing 'q', got %v", mgr.State)
	}

	activeFg := mgr.Foreground.(*Foreground)
	if !strings.Contains(activeFg.input.Value(), "q") {
		t.Errorf("expected search input to receive 'q', got %q", activeFg.input.Value())
	}
}

func TestManager_MainView_EscCancelsReplyWithoutQuitting(t *testing.T) {
	bg := newTestModel(80, 24)
	bg.FocusedOn = Input
	bg.IsReply = true
	bg.ReplyTo = &types.FormattedMessage{
		ID:      1,
		Sender:  "Alice",
		Content: "Hello",
	}

	mgr := Manager{
		State:        MainView,
		WindowWidth:  80,
		WindowHeight: 24,
		Foreground:   &Foreground{},
		Background:   bg,
	}

	// Press Esc while replying in MainView
	mgrModel, cmd := mgr.Update(tea.KeyMsg{Type: tea.KeyEsc})
	mgr = mgrModel.(Manager)

	// Must NOT return tea.Quit cmd
	if cmd != nil {
		msg := cmd()
		if _, ok := msg.(tea.QuitMsg); ok {
			t.Fatalf("expected Esc in MainView not to return tea.Quit")
		}
	}

	// State must remain MainView
	if mgr.State != MainView {
		t.Errorf("expected Manager state to remain MainView, got %v", mgr.State)
	}

	// Background model must have canceled reply and moved focus to Main
	updatedBg := mgr.Background.(Model)
	if updatedBg.IsReply {
		t.Errorf("expected IsReply=false after Esc, got true")
	}
	if updatedBg.ReplyTo != nil {
		t.Errorf("expected ReplyTo=nil after Esc, got %+v", updatedBg.ReplyTo)
	}
	if updatedBg.FocusedOn != Main {
		t.Errorf("expected FocusedOn=Main after Esc, got %v", updatedBg.FocusedOn)
	}
}

func TestManager_MainView_InputAllowsTypingQ(t *testing.T) {
	bg := newTestModel(80, 24)
	bg.FocusedOn = Input
	bg.Input.SetValue("")

	mgr := Manager{
		State:        MainView,
		WindowWidth:  80,
		WindowHeight: 24,
		Foreground:   &Foreground{},
		Background:   bg,
	}

	// Typing 'q' while in Input must NOT quit
	mgrModel, cmd := mgr.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	mgr = mgrModel.(Manager)

	if cmd != nil {
		msg := cmd()
		if _, ok := msg.(tea.QuitMsg); ok {
			t.Fatalf("expected typing 'q' in Input not to return tea.Quit")
		}
	}

	updatedBg := mgr.Background.(Model)
	if updatedBg.Input.Value() != "q" {
		t.Errorf("expected input to receive 'q', got %q", updatedBg.Input.Value())
	}
}

func TestForeground_StoriesModal_Rendering_EmptyState(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	fgModel, _ = fg.Update(OpenModalMsg{
		ModalMode: ModalModeShowStories,
	})
	fg = fgModel.(*Foreground)

	// Simulate GetAllStoriesMsg completed with 0 stories
	fgModel, _ = fg.Update(types.GetAllStoriesMsg{Stories: []types.Stories{}})
	fg = fgModel.(*Foreground)

	view := fg.View()
	if !strings.Contains(view, "Stories (0)") {
		t.Errorf("expected view to contain 'Stories (0)', got:\n%s", view)
	}
	if !strings.Contains(view, "No stories available") {
		t.Errorf("expected view to contain 'No stories available', got:\n%s", view)
	}
	if !strings.Contains(view, "Navigate") || !strings.Contains(view, "View Story") || !strings.Contains(view, "Close") {
		t.Errorf("expected footer hints in stories view, got:\n%s", view)
	}
}

func TestForeground_StoriesModal_Rendering_WithStories(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	stories := []types.Stories{
		{
			UserInfo:   types.UserInfo{FirstName: "Alice", LastName: "Smith", Username: "alice_s", PeerID: "101"},
			ID:         1,
			MediaType:  "photo",
			Date:       time.Now().Add(-2 * time.Hour),
			ExpireDate: time.Now().Add(22 * time.Hour),
			Caption:    "Beach sunset",
		},
		{
			UserInfo:  types.UserInfo{FirstName: "Bob", Premium: true, PeerID: "102"},
			ID:        2,
			MediaType: "video",
			IsPinned:  true,
			Date:      time.Now().Add(-15 * time.Minute),
		},
	}

	fgModel, _ = fg.Update(OpenModalMsg{
		ModalMode: ModalModeShowStories,
		Stories:   stories,
	})
	fg = fgModel.(*Foreground)

	view := fg.View()
	if !strings.Contains(view, "Stories (2)") {
		t.Errorf("expected view to contain 'Stories (2)', got:\n%s", view)
	}
	if !strings.Contains(view, "Alice Smith") || !strings.Contains(view, "@alice_s") {
		t.Errorf("expected view to contain Alice Smith and @alice_s, got:\n%s", view)
	}
	if !strings.Contains(view, "📸") || !strings.Contains(view, "Beach sunset") {
		t.Errorf("expected photo icon and caption, got:\n%s", view)
	}
	if !strings.Contains(view, "Bob") || !strings.Contains(view, "⭐") || !strings.Contains(view, "🎥") || !strings.Contains(view, "📌") {
		t.Errorf("expected Bob with star badge, video icon, and pin, got:\n%s", view)
	}
	if !strings.Contains(view, "Navigate") || !strings.Contains(view, "View Story") || !strings.Contains(view, "Close") {
		t.Errorf("expected footer hints in stories view, got:\n%s", view)
	}
}

func TestForeground_StoriesModal_DirectArrowNavigation(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	stories := []types.Stories{
		{UserInfo: types.UserInfo{FirstName: "Alice", PeerID: "101"}, ID: 1},
		{UserInfo: types.UserInfo{FirstName: "Bob", PeerID: "102"}, ID: 2},
	}

	fgModel, _ = fg.Update(OpenModalMsg{
		ModalMode: ModalModeShowStories,
		Stories:   stories,
	})
	fg = fgModel.(*Foreground)

	if fg.stories.Index() != 0 {
		t.Fatalf("expected initial index 0, got %d", fg.stories.Index())
	}

	// Down arrow
	fgModel, _ = fg.Update(tea.KeyMsg{Type: tea.KeyDown})
	fg = fgModel.(*Foreground)
	if fg.stories.Index() != 1 {
		t.Errorf("expected Down arrow to move to index 1, got %d", fg.stories.Index())
	}

	// Up arrow
	fgModel, _ = fg.Update(tea.KeyMsg{Type: tea.KeyUp})
	fg = fgModel.(*Foreground)
	if fg.stories.Index() != 0 {
		t.Errorf("expected Up arrow to move to index 0, got %d", fg.stories.Index())
	}
}

func TestForeground_StoriesModal_FetchingIndicator(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	// Open modal with no stories (initial fetch)
	fgModel, cmd := fg.Update(OpenModalMsg{
		ModalMode: ModalModeShowStories,
		Stories:   nil,
	})
	fg = fgModel.(*Foreground)

	if !fg.storiesLoading {
		t.Errorf("expected storiesLoading to be true when opened with nil stories")
	}
	if cmd == nil {
		t.Errorf("expected spinner tick command when storiesLoading is true")
	}

	view := fg.View()
	if !strings.Contains(view, "Fetching stories from Telegram...") {
		t.Errorf("expected view to contain 'Fetching stories from Telegram...', got:\n%s", view)
	}

	// Receive stories
	stories := []types.Stories{
		{UserInfo: types.UserInfo{FirstName: "Charlie", PeerID: "103"}, ID: 3},
	}
	fgModel, _ = fg.Update(types.GetAllStoriesMsg{Stories: stories})
	fg = fgModel.(*Foreground)

	if fg.storiesLoading {
		t.Errorf("expected storiesLoading to be false after receiving stories")
	}
	viewAfter := fg.View()
	if !strings.Contains(viewAfter, "Charlie") {
		t.Errorf("expected view to contain Charlie after stories arrived, got:\n%s", viewAfter)
	}
}

func TestForeground_StoriesModal_DownloadingIndicator(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	stories := []types.Stories{
		{UserInfo: types.UserInfo{FirstName: "Alice", PeerID: "101"}, ID: 1},
	}
	fgModel, _ = fg.Update(OpenModalMsg{
		ModalMode: ModalModeShowStories,
		Stories:   stories,
	})
	fg = fgModel.(*Foreground)

	// Press Enter to download story
	fgModel, cmd := fg.Update(tea.KeyMsg{Type: tea.KeyEnter})
	fg = fgModel.(*Foreground)

	if !fg.isDownloadingStory {
		t.Errorf("expected isDownloadingStory to be true after pressing Enter")
	}
	if cmd == nil {
		t.Errorf("expected batch command including spinner tick on Enter")
	}

	view := fg.View()
	if !strings.Contains(view, "Downloading...") {
		t.Errorf("expected view to contain 'Downloading...', got:\n%s", view)
	}
	if !strings.Contains(view, "Downloading media...") {
		t.Errorf("expected header to contain 'Downloading media...', got:\n%s", view)
	}
	if !strings.Contains(view, "Downloading story media...") {
		t.Errorf("expected footer to contain 'Downloading story media...', got:\n%s", view)
	}

	// Spinner tick updates and continues
	fgModel, tickCmd := fg.Update(spinner.TickMsg{Time: time.Now()})
	fg = fgModel.(*Foreground)
	if tickCmd == nil {
		t.Errorf("expected tickCmd to be returned while downloading")
	}

	// Download completes
	fgModel, _ = fg.Update(types.StoriesDownloadStatusMsg{
		Done: true,
		Peer: types.Peer{ID: "101"},
	})
	fg = fgModel.(*Foreground)

	if fg.isDownloadingStory {
		t.Errorf("expected isDownloadingStory to be false after download completed")
	}
	viewAfter := fg.View()
	if strings.Contains(viewAfter, "Downloading") {
		t.Errorf("expected view to no longer contain 'Downloading', got:\n%s", viewAfter)
	}
}

func TestForeground_StoriesModal_DownloadingErrorCleanedUp(t *testing.T) {
	fg := &Foreground{}
	fgModel, _ := fg.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fg = fgModel.(*Foreground)

	stories := []types.Stories{
		{UserInfo: types.UserInfo{FirstName: "Alice", PeerID: "101"}, ID: 1},
	}
	fgModel, _ = fg.Update(OpenModalMsg{
		ModalMode: ModalModeShowStories,
		Stories:   stories,
	})
	fg = fgModel.(*Foreground)

	// Press Enter to start download
	fgModel, _ = fg.Update(tea.KeyMsg{Type: tea.KeyEnter})
	fg = fgModel.(*Foreground)

	if !fg.isDownloadingStory {
		t.Fatalf("expected isDownloadingStory to be true")
	}

	// Error occurs during download
	downloadErr := errors.New("network timeout")
	fgModel, _ = fg.Update(types.StoriesDownloadStatusMsg{
		Err:  downloadErr,
		Peer: types.Peer{ID: "101"},
	})
	fg = fgModel.(*Foreground)

	if fg.isDownloadingStory {
		t.Errorf("expected isDownloadingStory to be false after error")
	}
	if fg.Error == nil || fg.Error.Error() != "network timeout" {
		t.Errorf("expected error to be recorded, got %v", fg.Error)
	}
	selectedStory := fg.stories.Items()[0].(types.Stories)
	if selectedStory.IsSelected {
		t.Errorf("expected story IsSelected to be false after download error")
	}
}

func TestReactionModalRender(t *testing.T) {
	fg := &Foreground{
		ModalMode:    ModalModeSendReaction,
		windowWidth:  80,
		windowHeight: 24,
	}
	for _, em := range defaultReactionEmojis {
		norm := normalizeEmojiDisplay(em)
		wAnsi := ansi.StringWidth(norm)
		wLip := lipgloss.Width(norm)
		if wAnsi != 2 || wLip != 2 {
			t.Logf("Emoji %q (norm %q): ansi=%d lip=%d", em, norm, wAnsi, wLip)
		}
	}
	view := fg.View()
	if strings.Contains(view, "Loading reactions...") {
		t.Errorf("reaction modal should not display 'Loading reactions...' when default emojis are available")
	}
	lines := strings.Split(view, "\n")
	for i, l := range lines {
		w := ansi.StringWidth(l)
		if w > 80 {
			t.Errorf("line %d width %d exceeds window width 80: %q", i, w, l)
		}
	}
}

func TestManager_ReactionModal_NoOverflow(t *testing.T) {
	bg := dummyModel{text: "background"}
	fg := &Foreground{
		ModalMode:    ModalModeSendReaction,
		windowWidth:  80,
		windowHeight: 24,
	}
	mgr := Manager{
		State:        ModalView,
		WindowWidth:  80,
		WindowHeight: 24,
		Foreground:   fg,
		Background:   bg,
	}
	compositeView := mgr.View()
	lines := strings.Split(compositeView, "\n")
	if len(lines) > 24 {
		t.Errorf("compositeView line count %d exceeds window height 24", len(lines))
	}
	for i, line := range lines {
		w := ansi.StringWidth(line)
		if w > 80 {
			t.Errorf("line %d width %d exceeds window width 80: %q", i, w, line)
		}
	}
	if strings.Contains(compositeView, "Loading reactions...") {
		t.Errorf("compositeView should not contain 'Loading reactions...'")
	}
}

func TestManager_ReactionModal_AllSelectionsNoOverflow(t *testing.T) {
	tgReactions := []string{
		"❤", "👍", "👎", "🔥", "🥰", "👏", "😁", "🤔",
		"🤯", "😱", "🤬", "😢", "🎉", "🤩", "🤮", "💩",
		"🙏", "👌", "🕊", "🤡", "🥱", "🥴", "😍", "🐳",
		"🌚", "🌭", "💯", "🤣", "⚡", "🍌", "🏆",
	}
	allReactions := make([]types.Reaction, len(tgReactions))
	for i, em := range tgReactions {
		allReactions[i] = types.Reaction{
			AvailableReaction: tg.AvailableReaction{Reaction: em},
		}
	}

	bg := dummyModel{text: "background line with some text on the right side           09:27 AM"}
	for idx := range tgReactions {
		fg := &Foreground{
			ModalMode:             ModalModeSendReaction,
			windowWidth:           80,
			windowHeight:          24,
			allReactions:          allReactions,
			selectedReactionIndex: idx,
		}
		mgr := Manager{
			State:        ModalView,
			WindowWidth:  80,
			WindowHeight: 24,
			Foreground:   fg,
			Background:   bg,
		}
		view := mgr.View()
		lines := strings.Split(view, "\n")
		if len(lines) > 24 {
			t.Fatalf("at selection index %d: line count %d > 24", idx, len(lines))
		}
		for lineIdx, line := range lines {
			w := ansi.StringWidth(line)
			if w >= 80 {
				t.Fatalf("at selection index %d, line %d: width %d >= 80 (line: %q)", idx, lineIdx, w, line)
			}
		}
	}
}

func TestForeground_DeleteMessageModal_Rendering(t *testing.T) {
	fg := &Foreground{
		ModalMode:    ModalModeDeleteMessage,
		windowWidth:  80,
		windowHeight: 24,
		Message: &types.FormattedMessage{
			ID:      10,
			Sender:  "John",
			Content: "Are we still meeting for lunch at noon?",
		},
	}

	view := fg.View()
	t.Logf("Rendered Delete Modal with message:\n%s", view)

	if !strings.Contains(view, "Delete Message") {
		t.Errorf("expected view to contain 'Delete Message', got:\n%s", view)
	}
	if !strings.Contains(view, "Are you sure you want to delete this message?") {
		t.Errorf("expected view to contain question, got:\n%s", view)
	}
	if !strings.Contains(view, "meeting for lunch") {
		t.Errorf("expected view to contain snippet, got:\n%s", view)
	}
	if !strings.Contains(view, "This action cannot be undone.") {
		t.Errorf("expected view to contain warning, got:\n%s", view)
	}
	if !strings.Contains(view, "Delete") || !strings.Contains(view, "Cancel") {
		t.Errorf("expected view to contain action buttons, got:\n%s", view)
	}

	// Test with nil message (fallback)
	fgNil := &Foreground{
		ModalMode:    ModalModeDeleteMessage,
		windowWidth:  80,
		windowHeight: 24,
	}
	viewNil := fgNil.View()
	t.Logf("Rendered Delete Modal without message:\n%s", viewNil)

	if !strings.Contains(viewNil, "Delete Message") {
		t.Errorf("expected viewNil to contain 'Delete Message'")
	}
	if !strings.Contains(viewNil, "Are you sure you want to delete this message?") {
		t.Errorf("expected viewNil to contain question")
	}

	// Ensure compositing within window bounds
	bg := dummyModel{text: "background line with some text on the right side"}
	mgr := Manager{
		State:        ModalView,
		WindowWidth:  80,
		WindowHeight: 24,
		Foreground:   fg,
		Background:   bg,
	}
	mgrView := mgr.View()
	lines := strings.Split(mgrView, "\n")
	if len(lines) > 24 {
		t.Fatalf("manager view line count %d > 24", len(lines))
	}
	for lineIdx, line := range lines {
		w := ansi.StringWidth(line)
		if w > 80 {
			t.Fatalf("at line %d: width %d > 80", lineIdx, w)
		}
	}
}
