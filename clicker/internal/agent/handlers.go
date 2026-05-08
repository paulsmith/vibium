package agent

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vibium/clicker/internal/api"
	"github.com/vibium/clicker/internal/bidi"
	"github.com/vibium/clicker/internal/browser"
	"github.com/vibium/clicker/internal/log"
)

// Handlers manages browser session state and executes tool calls.
type Handlers struct {
	launchResult   *browser.LaunchResult
	client         *bidi.Client
	conn           *bidi.Connection
	screenshotDir  string
	headless       bool
	profileDir     string
	extensions     []string
	initScripts    []string
	allowedDomains []string
	connectURL     string            // remote BiDi WebSocket URL (empty = local browser)
	connectHeaders http.Header       // headers for remote WebSocket connection
	refMap         map[string]string // @e1 -> CSS selector
	lastMap        string            // last map output (for diff)
	recorder       *api.Recorder
	downloadDir    string
	lastElementBox *api.BoxInfo // stashed by AgentSession.SetLastElementBox via callback
	activeContext  string       // last page context switched to or created
	pageLabels     map[string]string
	consoleBuffer  []consoleEntry
	errorBuffer    []pageErrorEntry
	dialogBuffer   []dialogEntry
	activityBuffer []activityEntry
	networkBuffer  []networkEntry
	routeIntercept string
	routeRules     []networkRouteRule
	harRecording   bool
	cdpProfiler    *cdpProfilerSession
}

type cdpProfilerSession struct {
	conn *websocket.Conn
	id   int
}

type consoleEntry struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type pageErrorEntry struct {
	Message string `json:"message"`
}

type dialogEntry struct {
	Type         string `json:"type"`
	Message      string `json:"message"`
	DefaultValue string `json:"defaultValue,omitempty"`
	Warning      string `json:"warning,omitempty"`
	Time         string `json:"time"`
}

type activityEntry struct {
	Time   string `json:"time"`
	Tool   string `json:"tool"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type networkEntry struct {
	Event           string      `json:"event"`
	RequestID       string      `json:"requestId,omitempty"`
	URL             string      `json:"url,omitempty"`
	Method          string      `json:"method,omitempty"`
	Type            string      `json:"type,omitempty"`
	Status          int         `json:"status,omitempty"`
	Time            string      `json:"time"`
	RequestHeaders  []harHeader `json:"requestHeaders,omitempty"`
	ResponseHeaders []harHeader `json:"responseHeaders,omitempty"`
	RequestBody     string      `json:"requestBody,omitempty"`
	ResponseBody    string      `json:"responseBody,omitempty"`
	ResponseMime    string      `json:"responseMime,omitempty"`
}

type harHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type networkRouteRule struct {
	Pattern     string            `json:"pattern"`
	Action      string            `json:"action"`
	Body        string            `json:"body,omitempty"`
	Status      int               `json:"status,omitempty"`
	ContentType string            `json:"contentType,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
}

type harBodyCapture struct {
	URL          string `json:"url"`
	Method       string `json:"method"`
	RequestBody  string `json:"requestBody,omitempty"`
	ResponseBody string `json:"responseBody,omitempty"`
	ResponseMime string `json:"responseMime,omitempty"`
}

type pageDetail struct {
	Index       int    `json:"index"`
	Context     string `json:"context"`
	UserContext string `json:"userContext,omitempty"`
	Label       string `json:"label,omitempty"`
	URL         string `json:"url"`
	Active      bool   `json:"active"`
}

type deviceMetadata struct {
	UserAgent string
	IsMobile  bool
	HasTouch  bool
}

// NewHandlers creates a new Handlers instance.
// screenshotDir specifies where screenshots are saved. If empty, file saving is disabled.
// headless controls whether the browser is launched in headless mode.
func NewHandlers(screenshotDir string, headless bool, connectURL string, connectHeaders http.Header, profileDir string, extensions []string, initScripts []string, allowedDomains []string) *Handlers {
	return &Handlers{
		screenshotDir:  screenshotDir,
		headless:       headless,
		profileDir:     profileDir,
		extensions:     extensions,
		initScripts:    initScripts,
		allowedDomains: allowedDomains,
		connectURL:     connectURL,
		connectHeaders: connectHeaders,
	}
}

// newSession creates an AgentSession that writes element box info back to
// h.lastElementBox so Call() can include it in RecordActionEnd.
func (h *Handlers) newSession() *api.AgentSession {
	s := api.NewAgentSession(h.client)
	s.Context = h.activeContext
	s.OnBoxSet = func(box *api.BoxInfo) {
		h.lastElementBox = box
	}
	return s
}

// Call executes a tool by name with the given arguments.
// When recording is active, it wraps the dispatch with RecordAction/RecordActionEnd
// to produce before/after events (matching the API path), and captures a
// screenshot after each non-recording action completes.
func (h *Handlers) Call(name string, args map[string]interface{}) (*ToolsCallResult, error) {
	log.Debug("tool call", "name", name, "args", args)

	// Inject a synthetic find trace event before selector-based actions
	// so CLI recordings match the JS client's find→action pairs.
	// Skip @e refs — those come from an explicit find the user already ran.
	if h.recorder != nil && h.recorder.IsRecording() && needsFindStep(name) {
		if sel, ok := args["selector"].(string); ok && sel != "" && !strings.HasPrefix(sel, "@e") {
			h.recordFindStep(sel)
		}
	}

	var callId string
	if h.recorder != nil && h.recorder.IsRecording() && !isRecordingCommand(name) {
		callId = h.recorder.NextCallId()
		pageId := h.getContext()
		// Resolve @e1 refs to real selectors so the trace shows meaningful selectors
		recordArgs := h.resolveRefsInArgs(args)
		h.recorder.RecordAction(callId, mcpToolToMethod(name), recordArgs, "", pageId)
		h.lastElementBox = nil
	}

	result, err := h.dispatch(name, args)
	h.recordActivity(name, err)

	endTime := time.Now()

	// Read and clear the element box stashed by AgentSession.SetLastElementBox
	box := h.lastElementBox
	h.lastElementBox = nil

	// Per-action screenshot: capture after successful non-recording commands
	if err == nil && h.recorder != nil && h.recorder.IsRecording() && !isRecordingCommand(name) {
		api.CaptureRecordingScreenshot(h.newSession(), h.recorder, endTime)
	}

	if callId != "" {
		h.recorder.RecordActionEnd(callId, "", endTime, box)
	}

	return result, err
}

func (h *Handlers) recordActivity(name string, err error) {
	status := "ok"
	errorText := ""
	if err != nil {
		status = "error"
		errorText = err.Error()
	}
	h.activityBuffer = append(h.activityBuffer, activityEntry{
		Time:   time.Now().Format(time.RFC3339Nano),
		Tool:   name,
		Status: status,
		Error:  errorText,
	})
	if len(h.activityBuffer) > 200 {
		h.activityBuffer = h.activityBuffer[len(h.activityBuffer)-200:]
	}
}

// dispatch routes a tool call to the appropriate handler method.
func (h *Handlers) dispatch(name string, args map[string]interface{}) (*ToolsCallResult, error) {
	switch name {
	case "browser_start":
		return h.browserLaunch(args)
	case "browser_navigate":
		return h.browserNavigate(args)
	case "browser_click":
		return h.browserClick(args)
	case "browser_type":
		return h.browserType(args)
	case "browser_screenshot":
		return h.browserScreenshot(args)
	case "browser_find":
		return h.browserFind(args)
	case "browser_evaluate":
		return h.browserEvaluate(args)
	case "browser_stop":
		return h.browserQuit(args)
	case "browser_get_text":
		return h.browserGetText(args)
	case "browser_get_url":
		return h.browserGetURL(args)
	case "browser_get_title":
		return h.browserGetTitle(args)
	case "browser_console":
		return h.browserConsole(args)
	case "browser_errors":
		return h.browserErrors(args)
	case "browser_vitals":
		return h.browserVitals(args)
	case "browser_react_tree":
		return h.browserReactTree(args)
	case "browser_react_inspect":
		return h.browserReactInspect(args)
	case "browser_react_renders_start":
		return h.browserReactRendersStart(args)
	case "browser_react_renders_stop":
		return h.browserReactRendersStop(args)
	case "browser_react_suspense":
		return h.browserReactSuspense(args)
	case "browser_profiler_start":
		return h.browserProfilerStart(args)
	case "browser_profiler_stop":
		return h.browserProfilerStop(args)
	case "browser_inspect":
		return h.browserInspect(args)
	case "browser_get_html":
		return h.browserGetHTML(args)
	case "browser_find_all":
		return h.browserFindAll(args)
	case "browser_wait":
		return h.browserWait(args)
	case "browser_hover":
		return h.browserHover(args)
	case "browser_select":
		return h.browserSelect(args)
	case "browser_scroll":
		return h.browserScroll(args)
	case "browser_keys":
		return h.browserKeys(args)
	case "browser_key_down":
		return h.browserKeyDown(args)
	case "browser_key_up":
		return h.browserKeyUp(args)
	case "browser_keyboard_type":
		return h.browserKeyboardType(args)
	case "browser_insert_text":
		return h.browserInsertText(args)
	case "browser_clipboard_read":
		return h.browserClipboardRead(args)
	case "browser_clipboard_write":
		return h.browserClipboardWrite(args)
	case "browser_clipboard_copy":
		return h.browserClipboardCopy(args)
	case "browser_clipboard_paste":
		return h.browserClipboardPaste(args)
	case "browser_network_requests":
		return h.browserNetworkRequests(args)
	case "browser_network_route":
		return h.browserNetworkRoute(args)
	case "browser_network_unroute":
		return h.browserNetworkUnroute(args)
	case "browser_network_routes":
		return h.browserNetworkRoutes(args)
	case "browser_network_har_start":
		return h.browserNetworkHARStart(args)
	case "browser_network_har_stop":
		return h.browserNetworkHARStop(args)
	case "browser_add_init_script":
		return h.browserAddInitScript(args)
	case "browser_remove_init_script":
		return h.browserRemoveInitScript(args)
	case "browser_new_page":
		return h.browserNewPage(args)
	case "browser_list_pages":
		return h.browserListPages(args)
	case "browser_pages_detail":
		return h.browserPagesDetail(args)
	case "browser_switch_page":
		return h.browserSwitchPage(args)
	case "browser_close_page":
		return h.browserClosePage(args)
	case "browser_a11y_tree":
		return h.browserA11yTree(args)
	case "page_clock_install":
		return h.pageClockInstall(args)
	case "page_clock_fast_forward":
		return h.pageClockFastForward(args)
	case "page_clock_run_for":
		return h.pageClockRunFor(args)
	case "page_clock_pause_at":
		return h.pageClockPauseAt(args)
	case "page_clock_resume":
		return h.pageClockResume(args)
	case "page_clock_set_fixed_time":
		return h.pageClockSetFixedTime(args)
	case "page_clock_set_system_time":
		return h.pageClockSetSystemTime(args)
	case "page_clock_set_timezone":
		return h.pageClockSetTimezone(args)
	case "browser_fill":
		return h.browserFill(args)
	case "browser_press":
		return h.browserPress(args)
	case "browser_back":
		return h.browserBack(args)
	case "browser_forward":
		return h.browserForward(args)
	case "browser_reload":
		return h.browserReload(args)
	case "browser_get_value":
		return h.browserGetValue(args)
	case "browser_get_attribute":
		return h.browserGetAttribute(args)
	case "browser_is_visible":
		return h.browserIsVisible(args)
	case "browser_check":
		return h.browserCheck(args)
	case "browser_uncheck":
		return h.browserUncheck(args)
	case "browser_scroll_into_view":
		return h.browserScrollIntoView(args)
	case "browser_wait_for_url":
		return h.browserWaitForURL(args)
	case "browser_wait_for_load":
		return h.browserWaitForLoad(args)
	case "browser_sleep":
		return h.browserSleep(args)
	case "browser_map":
		return h.browserMap(args)
	case "browser_diff_map":
		return h.browserDiffMap(args)
	case "browser_pdf":
		return h.browserPDF(args)
	case "browser_highlight":
		return h.browserHighlight(args)
	case "browser_dblclick":
		return h.browserDblClick(args)
	case "browser_focus":
		return h.browserFocus(args)
	case "browser_count":
		return h.browserCount(args)
	case "browser_is_enabled":
		return h.browserIsEnabled(args)
	case "browser_is_checked":
		return h.browserIsChecked(args)
	case "browser_wait_for_text":
		return h.browserWaitForText(args)
	case "browser_wait_for_fn":
		return h.browserWaitForFn(args)
	case "browser_dialog_accept":
		return h.browserDialogAccept(args)
	case "browser_dialog_dismiss":
		return h.browserDialogDismiss(args)
	case "browser_dialog_pending":
		return h.browserDialogPending(args)
	case "browser_activity":
		return h.browserActivity(args)
	case "browser_get_cookies":
		return h.browserGetCookies(args)
	case "browser_set_cookie":
		return h.browserSetCookie(args)
	case "browser_delete_cookies":
		return h.browserDeleteCookies(args)
	case "browser_mouse_move":
		return h.browserMouseMove(args)
	case "browser_mouse_down":
		return h.browserMouseDown(args)
	case "browser_mouse_up":
		return h.browserMouseUp(args)
	case "browser_mouse_click":
		return h.browserMouseClick(args)
	case "browser_drag":
		return h.browserDrag(args)
	case "browser_set_viewport":
		return h.browserSetViewport(args)
	case "browser_get_viewport":
		return h.browserGetViewport(args)
	case "browser_get_window":
		return h.browserGetWindow(args)
	case "browser_set_window":
		return h.browserSetWindow(args)
	case "browser_emulate_media":
		return h.browserEmulateMedia(args)
	case "browser_set_geolocation":
		return h.browserSetGeolocation(args)
	case "browser_set_content":
		return h.browserSetContent(args)
	case "browser_frames":
		return h.browserFrames(args)
	case "browser_frame":
		return h.browserFrame(args)
	case "browser_upload":
		return h.browserUpload(args)
	case "browser_record_start":
		return h.browserRecordStart(args)
	case "browser_record_stop":
		return h.browserRecordStop(args)
	case "browser_record_start_group":
		return h.browserRecordStartGroup(args)
	case "browser_record_stop_group":
		return h.browserRecordStopGroup(args)
	case "browser_record_start_chunk":
		return h.browserRecordStartChunk(args)
	case "browser_record_stop_chunk":
		return h.browserRecordStopChunk(args)
	case "browser_storage_state":
		return h.browserStorageState(args)
	case "browser_restore_storage":
		return h.browserRestoreStorage(args)
	case "browser_download_set_dir":
		return h.browserDownloadSetDir(args)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

// isRecordingCommand returns true for commands that manage recording state
// (to avoid capturing screenshots of recording operations themselves).
func isRecordingCommand(name string) bool {
	switch name {
	case "browser_record_start", "browser_record_stop",
		"browser_record_start_group", "browser_record_stop_group",
		"browser_record_start_chunk", "browser_record_stop_chunk",
		"browser_screenshot":
		return true
	}
	return false
}

// needsFindStep returns true for commands that take a selector and perform an
// action (not find itself). These get a synthetic find trace event injected
// before dispatch so CLI recordings match the JS client's find→action pairs.
func needsFindStep(name string) bool {
	switch name {
	case "browser_click", "browser_dblclick", "browser_fill", "browser_type",
		"browser_press", "browser_hover", "browser_select",
		"browser_check", "browser_uncheck", "browser_focus",
		"browser_scroll_into_view", "browser_drag",
		"browser_get_text", "browser_get_html", "browser_get_value",
		"browser_get_attribute", "browser_is_visible",
		"browser_is_enabled", "browser_is_checked",
		"browser_upload", "browser_highlight":
		return true
	}
	return false
}

// recordFindStep emits a complete find trace event (before + screenshot + after)
// so that CLI recordings produce the same find→action pairs as the JS client.
func (h *Handlers) recordFindStep(selector string) {
	if h.recorder == nil || !h.recorder.IsRecording() {
		return
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return
	}

	callId := h.recorder.NextCallId()
	pageId := h.getContext()
	params := map[string]interface{}{"selector": selector}
	h.recorder.RecordAction(callId, "vibium:page.find", params, "", pageId)

	// Use the API path's polling find (handles page transitions, scrolls into view)
	script, scriptArgs := api.BuildFindScript(
		map[string]interface{}{"selector": selector}, false,
	)
	info, err := api.WaitForElementWithScript(s, ctx, script, scriptArgs, api.DefaultTimeout)

	endTime := time.Now()

	// Capture screenshot (element is now scrolled into view by the find script)
	api.CaptureRecordingScreenshot(s, h.recorder, endTime)

	var box *api.BoxInfo
	if err == nil && info != nil {
		box = &info.Box
	}
	h.recorder.RecordActionEnd(callId, "", endTime, box)
}

// getContext returns the first browsing context from the browser tree, or "".
func (h *Handlers) getContext() string {
	if h.client == nil {
		return ""
	}
	tree, err := h.client.GetTree()
	if err != nil || len(tree.Contexts) == 0 {
		return ""
	}
	return tree.Contexts[0].Context
}

// mcpToolToMethod maps an MCP tool name to a vibium: method name so the
// trace viewer shows the same action titles as the API path.
func mcpToolToMethod(name string) string {
	switch name {
	// Navigation
	case "browser_navigate":
		return "vibium:page.navigate"
	case "browser_back":
		return "vibium:page.back"
	case "browser_forward":
		return "vibium:page.forward"
	case "browser_reload":
		return "vibium:page.reload"

	// Element interaction
	case "browser_click":
		return "vibium:element.click"
	case "browser_dblclick":
		return "vibium:element.dblclick"
	case "browser_fill":
		return "vibium:element.fill"
	case "browser_type":
		return "vibium:element.type"
	case "browser_press":
		return "vibium:element.press"
	case "browser_hover":
		return "vibium:element.hover"
	case "browser_select":
		return "vibium:element.selectOption"
	case "browser_check":
		return "vibium:element.check"
	case "browser_uncheck":
		return "vibium:element.uncheck"
	case "browser_focus":
		return "vibium:element.focus"
	case "browser_scroll_into_view":
		return "vibium:element.scrollIntoView"
	case "browser_drag":
		return "vibium:element.dragTo"

	// Keyboard/mouse
	case "browser_keys":
		return "vibium:keyboard.press"
	case "browser_mouse_move":
		return "vibium:mouse.move"
	case "browser_mouse_down":
		return "vibium:mouse.down"
	case "browser_mouse_up":
		return "vibium:mouse.up"
	case "browser_mouse_click":
		return "vibium:mouse.click"
	case "browser_scroll":
		return "vibium:page.scroll"

	// Page queries
	case "browser_find":
		return "vibium:page.find"
	case "browser_find_all":
		return "vibium:page.findAll"
	case "browser_get_text":
		return "vibium:element.text"
	case "browser_get_html":
		return "vibium:element.html"
	case "browser_get_url":
		return "vibium:page.url"
	case "browser_get_title":
		return "vibium:page.title"
	case "browser_get_value":
		return "vibium:element.value"
	case "browser_get_attribute":
		return "vibium:element.attr"
	case "browser_is_visible":
		return "vibium:element.isVisible"
	case "browser_is_enabled":
		return "vibium:element.isEnabled"
	case "browser_is_checked":
		return "vibium:element.isChecked"
	case "browser_count":
		return "vibium:page.findAll"
	case "browser_evaluate":
		return "vibium:page.eval"
	case "browser_screenshot":
		return "vibium:page.screenshot"
	case "browser_pdf":
		return "vibium:page.pdf"
	case "browser_a11y_tree":
		return "vibium:page.a11yTree"

	// Waiting
	case "browser_wait":
		return "vibium:page.waitFor"
	case "browser_wait_for_url":
		return "vibium:page.waitForURL"
	case "browser_wait_for_load":
		return "vibium:page.waitForLoad"
	case "browser_wait_for_text":
		return "vibium:page.wait"
	case "browser_wait_for_fn":
		return "vibium:page.waitForFunction"
	case "browser_sleep":
		return "vibium:page.wait"

	// Pages
	case "browser_new_page":
		return "vibium:browser.newPage"
	case "browser_list_pages":
		return "vibium:browser.pages"
	case "browser_switch_page":
		return "vibium:page.activate"
	case "browser_close_page":
		return "vibium:page.close"

	// Viewport/window
	case "browser_set_viewport":
		return "vibium:page.setViewport"
	case "browser_get_viewport":
		return "vibium:page.viewport"
	case "browser_set_window":
		return "vibium:page.setWindow"
	case "browser_get_window":
		return "vibium:page.window"

	// Cookies/storage
	case "browser_get_cookies":
		return "vibium:context.cookies"
	case "browser_set_cookie":
		return "vibium:context.setCookies"
	case "browser_delete_cookies":
		return "vibium:context.clearCookies"
	case "browser_storage_state":
		return "vibium:context.storage"
	case "browser_restore_storage":
		return "vibium:context.setStorage"

	// Dialog
	case "browser_dialog_accept":
		return "vibium:dialog.accept"
	case "browser_dialog_dismiss":
		return "vibium:dialog.dismiss"

	// Media/content
	case "browser_emulate_media":
		return "vibium:page.emulateMedia"
	case "browser_set_geolocation":
		return "vibium:page.setGeolocation"
	case "browser_set_content":
		return "vibium:page.setContent"

	// Frames
	case "browser_frames":
		return "vibium:page.frames"
	case "browser_frame":
		return "vibium:page.frame"

	// Upload/download
	case "browser_upload":
		return "vibium:element.setFiles"
	case "browser_download_set_dir":
		return "vibium:download.saveAs"

	// Browser lifecycle
	case "browser_start":
		return "vibium:browser.newPage"
	case "browser_stop":
		return "vibium:browser.stop"

	// Map/highlight (vibium-specific)
	case "browser_map":
		return "vibium:page.eval"
	case "browser_diff_map":
		return "vibium:page.eval"
	case "browser_highlight":
		return "vibium:page.eval"

	// Clock
	case "page_clock_install":
		return "vibium:clock.install"
	case "page_clock_fast_forward":
		return "vibium:clock.fastForward"
	case "page_clock_run_for":
		return "vibium:clock.runFor"
	case "page_clock_pause_at":
		return "vibium:clock.pauseAt"
	case "page_clock_resume":
		return "vibium:clock.resume"
	case "page_clock_set_fixed_time":
		return "vibium:clock.setFixedTime"
	case "page_clock_set_system_time":
		return "vibium:clock.setSystemTime"
	case "page_clock_set_timezone":
		return "vibium:clock.setTimezone"

	default:
		return name
	}
}

// Close cleans up any active browser sessions.
func (h *Handlers) Close() {
	// Remote mode: end the BiDi session so chromedriver closes Chrome
	if h.connectURL != "" && h.client != nil {
		h.client.SendCommand("session.end", map[string]interface{}{})
	}
	if h.conn != nil {
		h.conn.Close()
		h.conn = nil
	}
	if h.launchResult != nil {
		h.launchResult.Close()
		h.launchResult = nil
	}
	h.client = nil
}

// browserLaunch launches a new browser session or connects to a remote one.
func (h *Handlers) browserLaunch(args map[string]interface{}) (*ToolsCallResult, error) {
	// If browser is already running, return success (no-op)
	if h.client != nil {
		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: "Browser already running",
			}},
		}, nil
	}

	// Remote browser connect mode
	if h.connectURL != "" {
		conn, client, sessionID, err := bidi.ConnectRemote(h.connectURL, h.connectHeaders)
		if err != nil {
			return nil, fmt.Errorf("failed to connect to remote browser: %w", err)
		}
		h.conn = conn
		h.client = client
		if err := h.enableEventBuffering(); err != nil {
			conn.Close()
			h.conn = nil
			h.client = nil
			return nil, fmt.Errorf("failed to subscribe to browser events: %w", err)
		}
		if err := h.installStartupInitScripts(); err != nil {
			conn.Close()
			h.conn = nil
			h.client = nil
			return nil, err
		}
		if err := h.installDomainGuard(); err != nil {
			conn.Close()
			h.conn = nil
			h.client = nil
			return nil, err
		}

		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: fmt.Sprintf("Connected to remote browser at %s (session %s)", h.connectURL, sessionID),
			}},
		}, nil
	}

	// Parse options — per-call headless overrides the default
	useHeadless := h.headless
	if val, ok := args["headless"].(bool); ok {
		useHeadless = val
	}

	// Launch browser
	launchResult, err := browser.Launch(browser.LaunchOptions{
		Headless:   useHeadless,
		ProfileDir: h.profileDir,
		Extensions: h.extensions,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to launch browser: %w", err)
	}

	// Use BiDi connection from launch if available, otherwise connect via WebSocket URL
	var conn *bidi.Connection
	if launchResult.BidiConn != nil {
		conn = launchResult.BidiConn
	} else {
		conn, err = bidi.Connect(launchResult.WebSocketURL)
		if err != nil {
			launchResult.Close()
			return nil, fmt.Errorf("failed to connect to browser: %w", err)
		}
	}

	h.launchResult = launchResult
	h.conn = conn
	h.client = bidi.NewClient(conn)
	if err := h.enableEventBuffering(); err != nil {
		launchResult.Close()
		h.launchResult = nil
		h.conn = nil
		h.client = nil
		return nil, fmt.Errorf("failed to subscribe to browser events: %w", err)
	}
	if err := h.installStartupInitScripts(); err != nil {
		launchResult.Close()
		h.launchResult = nil
		h.conn = nil
		h.client = nil
		return nil, err
	}
	if err := h.installDomainGuard(); err != nil {
		launchResult.Close()
		h.launchResult = nil
		h.conn = nil
		h.client = nil
		return nil, err
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Browser launched (headless: %v)", useHeadless),
		}},
	}, nil
}

func (h *Handlers) installStartupInitScripts() error {
	for _, path := range h.initScripts {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read init script %s: %w", path, err)
		}
		if _, err := h.browserAddInitScript(map[string]interface{}{"script": string(data), "userContext": "default"}); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handlers) installDomainGuard() error {
	if len(h.allowedDomains) == 0 || h.routeIntercept != "" {
		return nil
	}
	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return err
	}
	msg, err := h.client.SendCommand("network.addIntercept", map[string]interface{}{
		"phases":   []string{"beforeRequestSent"},
		"contexts": []interface{}{ctx},
	})
	if err != nil {
		return fmt.Errorf("failed to add domain guard intercept: %w", err)
	}
	var result struct {
		Intercept string `json:"intercept"`
	}
	if err := json.Unmarshal(msg.Result, &result); err != nil {
		return fmt.Errorf("failed to parse domain guard intercept: %w", err)
	}
	h.routeIntercept = result.Intercept
	return nil
}

// browserNavigate navigates to a URL.
func (h *Handlers) browserNavigate(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	url, ok := args["url"].(string)
	if !ok || url == "" {
		return nil, fmt.Errorf("url is required")
	}
	if !h.isURLAllowed(url) {
		return nil, fmt.Errorf("navigation blocked by allowed-domain policy: %s", url)
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.Navigate(s, ctx, url, "complete"); err != nil {
		return nil, fmt.Errorf("failed to navigate: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Navigated to %s", url),
		}},
	}, nil
}

// browserClick clicks an element.
func (h *Handlers) browserClick(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.Click(s, ctx, api.ElementParams{Selector: selector}); err != nil {
		return nil, fmt.Errorf("failed to click: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Clicked element: %s", selector),
		}},
	}, nil
}

// browserType types text into an element.
func (h *Handlers) browserType(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	text, ok := args["text"].(string)
	if !ok {
		return nil, fmt.Errorf("text is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.TypeInto(s, ctx, api.ElementParams{Selector: selector}, text); err != nil {
		return nil, fmt.Errorf("failed to type: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Typed into element: %s", selector),
		}},
	}, nil
}

// browserScreenshot captures a screenshot.
func (h *Handlers) browserScreenshot(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	fullPage, _ := args["fullPage"].(bool)
	annotate, _ := args["annotate"].(bool)

	// If annotate, run map first to get refs, then inject matching labels
	if annotate {
		if _, err := h.browserMap(map[string]interface{}{}); err != nil {
			return nil, fmt.Errorf("failed to map for annotation: %w", err)
		}

		// Build ordered list of selectors from refMap (@e1, @e2, ...)
		selectors := make([]string, 0, len(h.refMap))
		for i := 1; i <= len(h.refMap); i++ {
			ref := fmt.Sprintf("@e%d", i)
			if sel, ok := h.refMap[ref]; ok {
				selectors = append(selectors, sel)
			}
		}

		annotateScript := `(selectors) => {
			let count = 0;
			for (let i = 0; i < selectors.length; i++) {
				const el = document.querySelector(selectors[i]);
				if (!el) continue;
				const rect = el.getBoundingClientRect();
				if (rect.width === 0 || rect.height === 0) continue;
				const label = document.createElement('div');
				label.className = '__vibium_annotation';
				label.textContent = i + 1;
				label.style.cssText = 'position:fixed;z-index:2147483647;background:red;color:white;font:bold 11px sans-serif;padding:1px 4px;border-radius:8px;pointer-events:none;line-height:16px;min-width:16px;text-align:center;left:' + (rect.left - 2) + 'px;top:' + (rect.top - 2) + 'px;';
				document.body.appendChild(label);
				count++;
			}
			return JSON.stringify({count: count});
		}`
		if _, err := h.client.CallFunction("", annotateScript, []interface{}{selectors}); err != nil {
			return nil, fmt.Errorf("failed to annotate: %w", err)
		}
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	base64Data, err := api.Screenshot(s, ctx, fullPage)
	if err != nil {
		return nil, fmt.Errorf("failed to capture screenshot: %w", err)
	}

	// Clean up annotation labels
	if annotate {
		cleanupScript := `() => {
			document.querySelectorAll('.__vibium_annotation').forEach(el => el.remove());
			return 'cleaned';
		}`
		h.client.CallFunction("", cleanupScript, nil)
	}

	// If filename provided, save to file (only if screenshotDir is configured)
	if filename, ok := args["filename"].(string); ok && filename != "" {
		if h.screenshotDir == "" {
			return nil, fmt.Errorf("screenshot file saving is disabled (use --screenshot-dir to enable)")
		}

		// Create directory if it doesn't exist
		if err := os.MkdirAll(h.screenshotDir, 0755); err != nil {
			return nil, fmt.Errorf("failed to create screenshot directory: %w", err)
		}

		// Use only the basename to prevent path traversal
		safeName := filepath.Base(filename)
		fullPath := filepath.Join(h.screenshotDir, safeName)

		pngData, err := base64.StdEncoding.DecodeString(base64Data)
		if err != nil {
			return nil, fmt.Errorf("failed to decode screenshot: %w", err)
		}
		if err := os.WriteFile(fullPath, pngData, 0644); err != nil {
			return nil, fmt.Errorf("failed to save screenshot: %w", err)
		}
		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: fmt.Sprintf("Screenshot saved to %s", fullPath),
			}},
		}, nil
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type:     "image",
			Data:     base64Data,
			MimeType: "image/png",
		}},
	}, nil
}

// browserFind finds an element and returns its info.
// Supports CSS selector or semantic locators (text, label, placeholder, testid, xpath, alt, title).
func (h *Handlers) browserFind(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	// Check for semantic locators
	role, _ := args["role"].(string)
	text, _ := args["text"].(string)
	label, _ := args["label"].(string)
	placeholder, _ := args["placeholder"].(string)
	testid, _ := args["testid"].(string)
	xpath, _ := args["xpath"].(string)
	alt, _ := args["alt"].(string)
	title, _ := args["title"].(string)

	hasSemantic := role != "" || text != "" || label != "" || placeholder != "" || testid != "" || xpath != "" || alt != "" || title != ""

	if hasSemantic {
		timeout := api.DefaultTimeout
		if t, ok := args["timeout"].(float64); ok {
			timeout = time.Duration(t) * time.Millisecond
		}

		script := findBySemanticScript()
		result, err := pollCallFunction(h, script, []interface{}{role, text, label, placeholder, testid, xpath, alt, title}, timeout)
		if err != nil {
			desc := ""
			for _, pair := range []struct{ k, v string }{
				{"role", role}, {"text", text}, {"label", label}, {"placeholder", placeholder},
				{"testid", testid}, {"xpath", xpath}, {"alt", alt}, {"title", title},
			} {
				if pair.v != "" {
					if desc != "" {
						desc += ", "
					}
					desc += pair.k + "=" + pair.v
				}
			}
			return nil, fmt.Errorf("element not found: %s (timeout %s)", desc, timeout)
		}

		// Parse JSON result
		var found struct {
			Selector string `json:"selector"`
			Label    string `json:"label"`
		}
		if err := json.Unmarshal([]byte(fmt.Sprintf("%v", result)), &found); err != nil {
			return nil, fmt.Errorf("failed to parse find result: %w", err)
		}

		// Store ref in refMap
		h.refMap = make(map[string]string)
		h.refMap["@e1"] = found.Selector

		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: fmt.Sprintf("@e1 %s", found.Label),
			}},
		}, nil
	}

	// CSS selector mode
	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector or semantic locator (role, text, label, placeholder, testid, xpath, alt, title) is required")
	}
	selector = h.resolveSelector(selector)

	// Run getLabel in browser to get consistent label format (with scroll-into-view)
	labelScript := `(selector) => {
		` + GetLabelJS() + `
		const el = document.querySelector(selector);
		if (!el) return null;
		if (el.scrollIntoViewIfNeeded) {
			el.scrollIntoViewIfNeeded(true);
		} else {
			el.scrollIntoView({ block: 'center', inline: 'nearest' });
		}
		return getLabel(el);
	}`
	labelResult, err := h.client.CallFunction("", labelScript, []interface{}{selector})
	if err != nil {
		return nil, err
	}

	// Store ref in refMap
	h.refMap = make(map[string]string)
	h.refMap["@e1"] = selector

	labelStr := fmt.Sprintf("%v", labelResult)
	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("@e1 %s", labelStr),
		}},
	}, nil
}

// findBySemanticScript returns the JS function for finding elements by semantic criteria.
// Returns JSON: {"selector":"...","label":"...","tag":"...","text":"...","box":{...}}
func findBySemanticScript() string {
	return `(role, text, label, placeholder, testid, xpath, alt, title) => {
		` + GetSelectorJS() + `
		` + GetLabelJS() + `

		const IMPLICIT_ROLES = {
			A: (el) => el.hasAttribute('href') ? 'link' : '',
			AREA: (el) => el.hasAttribute('href') ? 'link' : '',
			ARTICLE: () => 'article',
			ASIDE: () => 'complementary',
			BUTTON: () => 'button',
			DETAILS: () => 'group',
			DIALOG: () => 'dialog',
			FOOTER: () => 'contentinfo',
			FORM: () => 'form',
			H1: () => 'heading', H2: () => 'heading', H3: () => 'heading',
			H4: () => 'heading', H5: () => 'heading', H6: () => 'heading',
			HEADER: () => 'banner',
			HR: () => 'separator',
			IMG: (el) => el.getAttribute('alt') ? 'img' : 'presentation',
			INPUT: (el) => {
				const t = (el.getAttribute('type') || 'text').toLowerCase();
				const map = {button:'button',checkbox:'checkbox',image:'button',
					number:'spinbutton',radio:'radio',range:'slider',
					reset:'button',search:'searchbox',submit:'button',text:'textbox',
					email:'textbox',tel:'textbox',url:'textbox',password:'textbox'};
				return map[t] || 'textbox';
			},
			LI: () => 'listitem',
			MAIN: () => 'main',
			MENU: () => 'list',
			NAV: () => 'navigation',
			OL: () => 'list',
			OPTION: () => 'option',
			OUTPUT: () => 'status',
			PROGRESS: () => 'progressbar',
			SECTION: () => 'region',
			SELECT: (el) => el.hasAttribute('multiple') ? 'listbox' : 'combobox',
			SUMMARY: () => 'button',
			TABLE: () => 'table',
			TBODY: () => 'rowgroup', THEAD: () => 'rowgroup', TFOOT: () => 'rowgroup',
			TD: () => 'cell',
			TEXTAREA: () => 'textbox',
			TH: () => 'columnheader',
			TR: () => 'row',
			UL: () => 'list',
		};

		function getImplicitRole(el) {
			const explicit = el.getAttribute('role');
			if (explicit) return explicit.toLowerCase();
			const fn = IMPLICIT_ROLES[el.tagName];
			return fn ? fn(el).toLowerCase() : '';
		}

		function getName(el) {
			const ariaLabel = el.getAttribute('aria-label');
			if (ariaLabel) return ariaLabel;
			const labelledBy = el.getAttribute('aria-labelledby');
			if (labelledBy) {
				const parts = labelledBy.split(/\s+/).map(id => {
					const ref = document.getElementById(id);
					return ref ? (ref.textContent || '').trim() : '';
				}).filter(Boolean);
				if (parts.length) return parts.join(' ');
			}
			if (el.id) {
				const assocLabel = document.querySelector('label[for="' + el.id + '"]');
				if (assocLabel) return (assocLabel.textContent || '').trim();
			}
			const ph = el.getAttribute('placeholder');
			if (ph) return ph;
			const altAttr = el.getAttribute('alt');
			if (altAttr) return altAttr;
			const titleAttr = el.getAttribute('title');
			if (titleAttr) return titleAttr;
			return (el.textContent || '').trim();
		}

		let el = null;

		if (role) {
			// Role-based matching: walk all elements, filter by role + other criteria
			const roleLower = role.toLowerCase();
			const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_ELEMENT);
			const found = [];
			let node;
			while (node = walker.nextNode()) {
				if (getImplicitRole(node) !== roleLower) continue;
				// Apply additional filters
				if (text && !(node.textContent || '').trim().includes(text)) continue;
				if (label) {
					const elName = getName(node);
					if (!elName.includes(label)) continue;
				}
				if (placeholder) {
					const ph = node.getAttribute('placeholder');
					if (!ph || !ph.includes(placeholder)) continue;
				}
				if (testid) {
					const tid = node.getAttribute('data-testid');
					if (tid !== testid) continue;
				}
				if (alt) {
					const a = node.getAttribute('alt');
					if (!a || !a.includes(alt)) continue;
				}
				if (title) {
					const t = node.getAttribute('title');
					if (!t || !t.includes(title)) continue;
				}
				found.push(node);
			}
			if (found.length === 0) return null;
			// Pick best: prefer shortest text match if text filter is used
			el = found[0];
			if (text && found.length > 1) {
				let bestLen = (el.textContent || '').length;
				for (let i = 1; i < found.length; i++) {
					const len = (found[i].textContent || '').length;
					if (len < bestLen) { el = found[i]; bestLen = len; }
				}
			}
		} else if (xpath) {
			const xresult = document.evaluate(xpath, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
			el = xresult.singleNodeValue;
		} else if (testid) {
			el = document.querySelector('[data-testid="' + testid.replace(/"/g, '\\"') + '"]');
		} else if (placeholder) {
			el = document.querySelector('[placeholder="' + placeholder.replace(/"/g, '\\"') + '"]');
		} else if (alt) {
			el = document.querySelector('[alt="' + alt.replace(/"/g, '\\"') + '"]');
		} else if (title) {
			el = document.querySelector('[title="' + title.replace(/"/g, '\\"') + '"]');
		} else if (label) {
			// Try <label> with for= attribute pointing to an input
			const labels = document.querySelectorAll('label');
			for (const lbl of labels) {
				if (lbl.textContent.trim().includes(label)) {
					if (lbl.htmlFor) {
						el = document.getElementById(lbl.htmlFor);
					} else {
						el = lbl.querySelector('input, textarea, select');
					}
					if (el) break;
				}
			}
			// Fallback: aria-label
			if (!el) {
				el = document.querySelector('[aria-label="' + label.replace(/"/g, '\\"') + '"]');
			}
			// Fallback: aria-labelledby
			if (!el) {
				const all = document.querySelectorAll('[aria-labelledby]');
				for (const candidate of all) {
					const labelId = candidate.getAttribute('aria-labelledby');
					const labelEl = document.getElementById(labelId);
					if (labelEl && labelEl.textContent.trim().includes(label)) {
						el = candidate;
						break;
					}
				}
			}
		} else if (text) {
			// Find leaf elements containing the text
			const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_ELEMENT, {
				acceptNode: (node) => {
					if (node.offsetWidth === 0 && node.offsetHeight === 0) return NodeFilter.FILTER_REJECT;
					const style = window.getComputedStyle(node);
					if (style.display === 'none' || style.visibility === 'hidden') return NodeFilter.FILTER_REJECT;
					return NodeFilter.FILTER_ACCEPT;
				}
			});
			let best = null;
			let bestLen = Infinity;
			let node;
			while (node = walker.nextNode()) {
				const content = node.textContent.trim();
				if (content.includes(text) && content.length < bestLen) {
					// Prefer the most specific (smallest text) match
					best = node;
					bestLen = content.length;
				}
			}
			el = best;
		}

		if (!el) return null;

		if (el.scrollIntoViewIfNeeded) {
			el.scrollIntoViewIfNeeded(true);
		} else {
			el.scrollIntoView({ block: 'center', inline: 'nearest' });
		}

		const rect = el.getBoundingClientRect();
		return JSON.stringify({
			selector: getSelector(el),
			label: getLabel(el),
			tag: el.tagName.toLowerCase(),
			text: (el.textContent || '').trim().substring(0, 100),
			box: { x: Math.round(rect.x), y: Math.round(rect.y), w: Math.round(rect.width), h: Math.round(rect.height) }
		});
	}`
}

// browserEvaluate executes JavaScript code in the browser.
func (h *Handlers) browserEvaluate(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	expression, ok := args["expression"].(string)
	if !ok || expression == "" {
		return nil, fmt.Errorf("expression is required")
	}

	result, err := h.client.Evaluate("", expression)
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate: %w", err)
	}

	// Format result as string
	var resultText string
	switch v := result.(type) {
	case string:
		resultText = v
	case nil:
		resultText = "null"
	default:
		resultText = fmt.Sprintf("%v", v)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: resultText,
		}},
	}, nil
}

// browserQuit closes the browser session.
func (h *Handlers) browserQuit(args map[string]interface{}) (*ToolsCallResult, error) {
	if h.client == nil {
		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: "No browser session to close",
			}},
		}, nil
	}

	h.Close()

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: "Browser session closed",
		}},
	}, nil
}

// browserNewPage creates a new browser page.
func (h *Handlers) browserNewPage(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	url, _ := args["url"].(string)
	label, _ := args["label"].(string)

	s := h.newSession()
	contextID, err := api.NewPage(s, url)
	if err != nil {
		return nil, fmt.Errorf("failed to create page: %w", err)
	}
	// Activate and track the new page so subsequent commands target it
	if err := api.SwitchPage(s, contextID); err != nil {
		return nil, fmt.Errorf("failed to activate new page: %w", err)
	}
	h.activeContext = contextID
	if label != "" {
		if h.pageLabels == nil {
			h.pageLabels = make(map[string]string)
		}
		h.pageLabels[label] = contextID
	}

	msg := "New page opened"
	if url != "" {
		msg = fmt.Sprintf("New page opened and navigated to %s", url)
	}
	if label != "" {
		msg += fmt.Sprintf(" (label: %s)", label)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: msg,
		}},
	}, nil
}

// browserListPages lists all open browser pages.
func (h *Handlers) browserListPages(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	pages, err := api.ListPages(s)
	if err != nil {
		return nil, fmt.Errorf("failed to get pages: %w", err)
	}

	var text string
	for i, page := range pages {
		label := h.labelForContext(page.Context)
		if label != "" {
			text += fmt.Sprintf("[%d] [%s] %s\n", i, label, page.URL)
		} else {
			text += fmt.Sprintf("[%d] %s\n", i, page.URL)
		}
	}
	if text == "" {
		text = "No pages open"
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: text,
		}},
	}, nil
}

func (h *Handlers) browserPagesDetail(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	s := h.newSession()
	pages, err := api.ListPages(s)
	if err != nil {
		return nil, fmt.Errorf("failed to get pages: %w", err)
	}
	active := h.activeContext
	if active == "" {
		active, _ = s.GetContextID()
	}
	details := make([]pageDetail, 0, len(pages))
	for i, page := range pages {
		details = append(details, pageDetail{
			Index:       i,
			Context:     page.Context,
			UserContext: page.UserContext,
			Label:       h.labelForContext(page.Context),
			URL:         page.URL,
			Active:      page.Context == active,
		})
	}
	data, _ := json.MarshalIndent(details, "", "  ")
	return textResult(string(data)), nil
}

// browserSwitchPage switches to a page by index or URL substring.
func (h *Handlers) browserSwitchPage(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	pages, err := api.ListPages(s)
	if err != nil {
		return nil, fmt.Errorf("failed to get pages: %w", err)
	}

	var contextID string

	// Try index first
	if idx, ok := args["index"].(float64); ok {
		i := int(idx)
		if i < 0 || i >= len(pages) {
			return nil, fmt.Errorf("page index %d out of range (0-%d)", i, len(pages)-1)
		}
		contextID = pages[i].Context
	} else if label, ok := args["label"].(string); ok && label != "" {
		contextID = h.pageLabels[label]
		if contextID == "" {
			url, hasURLFallback := args["url"].(string)
			if hasURLFallback && url != "" {
				for _, page := range pages {
					if strings.Contains(page.URL, url) {
						contextID = page.Context
						break
					}
				}
				if contextID == "" {
					return nil, fmt.Errorf("no page label or URL matching %q", label)
				}
			} else {
				return nil, fmt.Errorf("no page label %q", label)
			}
		}
	} else if url, ok := args["url"].(string); ok && url != "" {
		for _, page := range pages {
			if strings.Contains(page.URL, url) {
				contextID = page.Context
				break
			}
		}
		if contextID == "" {
			return nil, fmt.Errorf("no page matching URL %q", url)
		}
	} else {
		return nil, fmt.Errorf("index, label, or url is required")
	}

	if contextID == "" {
		return nil, fmt.Errorf("no matching page")
	}

	if err := api.SwitchPage(s, contextID); err != nil {
		return nil, err
	}
	h.activeContext = contextID

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Switched to page: %s", contextID),
		}},
	}, nil
}

func (h *Handlers) labelForContext(contextID string) string {
	for label, ctx := range h.pageLabels {
		if ctx == contextID {
			return label
		}
	}
	return ""
}

// browserClosePage closes a page by index (default: current page).
func (h *Handlers) browserClosePage(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	pages, err := api.ListPages(s)
	if err != nil {
		return nil, fmt.Errorf("failed to get pages: %w", err)
	}

	if len(pages) == 0 {
		return nil, fmt.Errorf("no pages open")
	}

	idx := -1
	if i, ok := args["index"].(float64); ok {
		idx = int(i)
	} else if h.activeContext != "" {
		// No index given — default to the active page
		for i, page := range pages {
			if page.Context == h.activeContext {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		idx = 0 // fall back to first page
	}

	if idx < 0 || idx >= len(pages) {
		return nil, fmt.Errorf("page index %d out of range (0-%d)", idx, len(pages)-1)
	}

	closedContext := pages[idx].Context
	if err := api.ClosePage(s, closedContext); err != nil {
		return nil, err
	}
	if h.activeContext == closedContext {
		h.activeContext = ""
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Closed page %d", idx),
		}},
	}, nil
}

// browserA11yTree returns the accessibility tree of the current page.
func (h *Handlers) browserA11yTree(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	interestingOnly := true
	if val, ok := args["everything"].(bool); ok {
		interestingOnly = !val
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	result, err := api.A11yTree(s, ctx, interestingOnly, "")
	if err != nil {
		return nil, fmt.Errorf("failed to get accessibility tree: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: result,
		}},
	}, nil
}

// browserHover moves the mouse over an element.
func (h *Handlers) browserHover(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.Hover(s, ctx, api.ElementParams{Selector: selector}); err != nil {
		return nil, fmt.Errorf("failed to hover: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Hovered over element: %s", selector),
		}},
	}, nil
}

// browserSelect selects an option in a <select> element.
func (h *Handlers) browserSelect(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	value, ok := args["value"].(string)
	if !ok || value == "" {
		return nil, fmt.Errorf("value is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.SelectOption(s, ctx, api.ElementParams{Selector: selector}, value); err != nil {
		return nil, fmt.Errorf("failed to select: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Selected value %q in %s", value, selector),
		}},
	}, nil
}

// browserScroll scrolls the page or an element.
func (h *Handlers) browserScroll(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	direction := "down"
	if d, ok := args["direction"].(string); ok && d != "" {
		direction = d
	}

	amount := 3
	if a, ok := args["amount"].(float64); ok {
		amount = int(a)
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	// Determine scroll target coordinates
	x, y := 0, 0
	if selector, ok := args["selector"].(string); ok && selector != "" {
		selector = h.resolveSelector(selector)
		info, err := api.ResolveElement(s, ctx, api.ElementParams{Selector: selector})
		if err != nil {
			return nil, err
		}
		x = int(info.Box.X + info.Box.Width/2)
		y = int(info.Box.Y + info.Box.Height/2)
	} else {
		x, y = 400, 300 // Viewport center fallback
	}

	// Map direction to deltas (120 pixels per scroll "notch")
	deltaX, deltaY := 0, 0
	pixels := amount * 120
	switch direction {
	case "down":
		deltaY = pixels
	case "up":
		deltaY = -pixels
	case "right":
		deltaX = pixels
	case "left":
		deltaX = -pixels
	default:
		return nil, fmt.Errorf("invalid direction: %q (use up, down, left, right)", direction)
	}

	if err := api.ScrollWheel(s, ctx, x, y, deltaX, deltaY); err != nil {
		return nil, fmt.Errorf("failed to scroll: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Scrolled %s by %d", direction, amount),
		}},
	}, nil
}

// browserKeys presses a key or key combination.
func (h *Handlers) browserKeys(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	keys, ok := args["keys"].(string)
	if !ok || keys == "" {
		return nil, fmt.Errorf("keys is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.PressKey(s, ctx, keys); err != nil {
		return nil, fmt.Errorf("failed to press keys: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Pressed keys: %s", keys),
		}},
	}, nil
}

func (h *Handlers) browserKeyDown(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	key, ok := args["key"].(string)
	if !ok || key == "" {
		return nil, fmt.Errorf("key is required")
	}
	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.KeyDown(s, ctx, key); err != nil {
		return nil, fmt.Errorf("failed to key down: %w", err)
	}
	return textResult(fmt.Sprintf("Key down: %s", key)), nil
}

func (h *Handlers) browserKeyUp(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	key, ok := args["key"].(string)
	if !ok || key == "" {
		return nil, fmt.Errorf("key is required")
	}
	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.KeyUp(s, ctx, key); err != nil {
		return nil, fmt.Errorf("failed to key up: %w", err)
	}
	return textResult(fmt.Sprintf("Key up: %s", key)), nil
}

func (h *Handlers) browserKeyboardType(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, ok := args["text"].(string)
	if !ok {
		return nil, fmt.Errorf("text is required")
	}
	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.TypeText(s, ctx, text); err != nil {
		return nil, fmt.Errorf("failed to type text: %w", err)
	}
	return textResult(fmt.Sprintf("Typed text: %s", text)), nil
}

func (h *Handlers) browserInsertText(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, ok := args["text"].(string)
	if !ok {
		return nil, fmt.Errorf("text is required")
	}
	if _, err := h.callStringScript(`(text) => {
		const el = document.activeElement;
		if (!el) return "no active element";
		const value = String(el.value || el.textContent || "");
		const start = typeof el.selectionStart === "number" ? el.selectionStart : value.length;
		const end = typeof el.selectionEnd === "number" ? el.selectionEnd : start;
		if ("value" in el) {
			const before = new InputEvent("beforeinput", { bubbles: true, cancelable: true, data: text, inputType: "insertText" });
			if (!el.dispatchEvent(before)) return "beforeinput canceled";
			el.value = value.slice(0, start) + text + value.slice(end);
			el.selectionStart = el.selectionEnd = start + text.length;
			el.dispatchEvent(new InputEvent("input", { bubbles: true, data: text, inputType: "insertText" }));
			el.dispatchEvent(new Event("change", { bubbles: true }));
		} else {
			document.execCommand("insertText", false, text);
		}
		return "ok";
	}`, []map[string]interface{}{{"type": "string", "value": text}}); err != nil {
		return nil, fmt.Errorf("failed to insert text: %w", err)
	}
	return textResult(fmt.Sprintf("Inserted text: %s", text)), nil
}

func (h *Handlers) browserAddInitScript(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	script, ok := args["script"].(string)
	if !ok || script == "" {
		return nil, fmt.Errorf("script is required")
	}
	userContext, _ := args["userContext"].(string)
	if userContext == "" {
		userContext = "default"
	}
	wrappedScript := fmt.Sprintf("() => { %s }", script)
	params := map[string]interface{}{
		"functionDeclaration": wrappedScript,
	}
	if userContext != "default" {
		params["userContexts"] = []string{userContext}
	}
	msg, err := h.client.SendCommand("script.addPreloadScript", params)
	if err != nil {
		return nil, fmt.Errorf("failed to add init script: %w", err)
	}
	var result struct {
		Script string `json:"script"`
	}
	if err := json.Unmarshal(msg.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to parse init script response: %w", err)
	}
	return textResult(result.Script), nil
}

func (h *Handlers) browserRemoveInitScript(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	scriptID, ok := args["script"].(string)
	if !ok || scriptID == "" {
		return nil, fmt.Errorf("script is required")
	}
	if _, err := h.client.SendCommand("script.removePreloadScript", map[string]interface{}{"script": scriptID}); err != nil {
		return nil, fmt.Errorf("failed to remove init script: %w", err)
	}
	return textResult(fmt.Sprintf("Removed init script: %s", scriptID)), nil
}

func (h *Handlers) browserClipboardRead(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, err := h.callStringScript(`async () => {
		return await navigator.clipboard.readText();
	}`, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to read clipboard: %w", err)
	}
	return textResult(text), nil
}

func (h *Handlers) browserClipboardWrite(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, ok := args["text"].(string)
	if !ok {
		return nil, fmt.Errorf("text is required")
	}
	if _, err := h.callStringScript(`async (text) => {
		await navigator.clipboard.writeText(text);
		return "ok";
	}`, []map[string]interface{}{{"type": "string", "value": text}}); err != nil {
		return nil, fmt.Errorf("failed to write clipboard: %w", err)
	}
	return textResult("Clipboard written"), nil
}

func (h *Handlers) browserClipboardCopy(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	if _, err := h.callStringScript(`() => {
		const ok = document.execCommand("copy");
		return ok ? "ok" : "copy command failed";
	}`, nil); err != nil {
		return nil, fmt.Errorf("failed to copy selected text: %w", err)
	}
	return textResult("Copied selected text"), nil
}

func (h *Handlers) browserClipboardPaste(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, _ := args["text"].(string)
	if text == "" {
		var err error
		text, err = h.callStringScript(`async () => {
			return await navigator.clipboard.readText();
		}`, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to read clipboard: %w", err)
		}
	}
	if _, err := h.callStringScript(`(text) => {
		const el = document.activeElement;
		if (!el) return "no active element";
		const start = typeof el.selectionStart === "number" ? el.selectionStart : String(el.value || el.textContent || "").length;
		const end = typeof el.selectionEnd === "number" ? el.selectionEnd : start;
		if ("value" in el) {
			el.value = String(el.value || "").slice(0, start) + text + String(el.value || "").slice(end);
			el.selectionStart = el.selectionEnd = start + text.length;
			el.dispatchEvent(new InputEvent("input", { bubbles: true, data: text, inputType: "insertFromPaste" }));
			el.dispatchEvent(new Event("change", { bubbles: true }));
		} else {
			document.execCommand("insertText", false, text);
		}
		return "ok";
	}`, []map[string]interface{}{{"type": "string", "value": text}}); err != nil {
		return nil, fmt.Errorf("failed to paste clipboard text: %w", err)
	}
	return textResult("Pasted clipboard text"), nil
}

func (h *Handlers) browserNetworkRequests(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	_ = h.drainEvents()

	filter, _ := args["filter"].(string)
	method, _ := args["method"].(string)
	typ, _ := args["type"].(string)
	clear, _ := args["clear"].(bool)
	status := 0
	if v, ok := args["status"].(float64); ok {
		status = int(v)
	}

	var out []networkEntry
	for _, entry := range h.networkBuffer {
		if filter != "" && !strings.Contains(entry.URL, filter) {
			continue
		}
		if method != "" && !strings.EqualFold(entry.Method, method) {
			continue
		}
		if typ != "" && !strings.EqualFold(entry.Type, typ) {
			continue
		}
		if status != 0 && entry.Status != status {
			continue
		}
		out = append(out, entry)
	}
	if clear {
		h.networkBuffer = nil
	}
	data, _ := json.MarshalIndent(out, "", "  ")
	return textResult(string(data)), nil
}

func (h *Handlers) browserNetworkRoute(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	pattern, _ := args["pattern"].(string)
	if pattern == "" {
		return nil, fmt.Errorf("pattern is required")
	}
	action, _ := args["action"].(string)
	if action == "" {
		action = "continue"
	}
	if action != "continue" && action != "abort" && action != "fulfill" {
		return nil, fmt.Errorf("invalid action %q", action)
	}
	if h.routeIntercept == "" {
		s := h.newSession()
		ctx, err := s.GetContextID()
		if err != nil {
			return nil, err
		}
		msg, err := h.client.SendCommand("network.addIntercept", map[string]interface{}{
			"phases":   []string{"beforeRequestSent"},
			"contexts": []interface{}{ctx},
		})
		if err != nil {
			return nil, fmt.Errorf("failed to add network intercept: %w", err)
		}
		var result struct {
			Intercept string `json:"intercept"`
		}
		if err := json.Unmarshal(msg.Result, &result); err != nil {
			return nil, fmt.Errorf("failed to parse intercept response: %w", err)
		}
		h.routeIntercept = result.Intercept
	}
	status := 200
	if v, ok := args["status"].(float64); ok {
		status = int(v)
	}
	headers := map[string]string{}
	if raw, ok := args["headers"].(map[string]interface{}); ok {
		for k, v := range raw {
			headers[k] = fmt.Sprintf("%v", v)
		}
	}
	rule := networkRouteRule{
		Pattern:     pattern,
		Action:      action,
		Body:        stringArg(args, "body"),
		Status:      status,
		ContentType: stringArg(args, "contentType"),
		Headers:     headers,
	}
	h.routeRules = append(h.routeRules, rule)
	return textResult(fmt.Sprintf("Route added: %s -> %s", pattern, action)), nil
}

func (h *Handlers) browserNetworkUnroute(args map[string]interface{}) (*ToolsCallResult, error) {
	pattern, _ := args["pattern"].(string)
	if pattern == "" {
		h.routeRules = nil
	} else {
		filtered := h.routeRules[:0]
		for _, rule := range h.routeRules {
			if rule.Pattern != pattern {
				filtered = append(filtered, rule)
			}
		}
		h.routeRules = filtered
	}
	if len(h.routeRules) == 0 && len(h.allowedDomains) == 0 && h.routeIntercept != "" && h.client != nil {
		_, _ = h.client.SendCommand("network.removeIntercept", map[string]interface{}{"intercept": h.routeIntercept})
		h.routeIntercept = ""
	}
	return textResult("Routes updated"), nil
}

func (h *Handlers) browserNetworkRoutes(args map[string]interface{}) (*ToolsCallResult, error) {
	data, _ := json.MarshalIndent(h.routeRules, "", "  ")
	return textResult(string(data)), nil
}

func (h *Handlers) browserNetworkHARStart(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	h.networkBuffer = nil
	h.harRecording = true
	if err := h.installHARBodyCapture(); err != nil {
		return nil, fmt.Errorf("failed to install HAR body capture: %w", err)
	}
	return textResult("HAR recording started"), nil
}

func (h *Handlers) browserNetworkHARStop(args map[string]interface{}) (*ToolsCallResult, error) {
	h.harRecording = false
	_ = h.collectHARBodyCapture()
	path, _ := args["path"].(string)
	if path == "" {
		path = "network.har"
	}
	data, err := json.MarshalIndent(buildHAR(h.networkBuffer), "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		return nil, fmt.Errorf("failed to write HAR: %w", err)
	}
	return textResult(fmt.Sprintf("HAR saved to %s", path)), nil
}

func (h *Handlers) installHARBodyCapture() error {
	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return err
	}
	if _, err := h.browserAddInitScript(map[string]interface{}{"script": harBodyCaptureScript, "userContext": "default"}); err != nil {
		return err
	}
	_, err = api.CallScript(s, ctx, "() => { "+harBodyCaptureScript+"; return true; }", []map[string]interface{}{})
	return err
}

func (h *Handlers) collectHARBodyCapture() error {
	if h.client == nil {
		return nil
	}
	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return err
	}
	raw, err := api.EvalSimpleScript(s, ctx, `() => JSON.stringify(window.__VIBIUM_HAR_BODIES__ || [])`)
	if err != nil {
		return err
	}
	var captures []harBodyCapture
	if err := json.Unmarshal([]byte(raw), &captures); err != nil {
		return err
	}
	for _, capture := range captures {
		for i := range h.networkBuffer {
			entry := &h.networkBuffer[i]
			if entry.URL != capture.URL {
				continue
			}
			if capture.Method != "" && entry.Method != "" && !strings.EqualFold(entry.Method, capture.Method) {
				continue
			}
			if capture.RequestBody != "" && entry.RequestBody == "" {
				entry.RequestBody = capture.RequestBody
			}
			if capture.ResponseBody != "" && entry.ResponseBody == "" {
				entry.ResponseBody = capture.ResponseBody
				entry.ResponseMime = capture.ResponseMime
			}
		}
	}
	return nil
}

const harBodyCaptureScript = `
(() => {
  if (window.__VIBIUM_HAR_CAPTURE_INSTALLED__) return;
  window.__VIBIUM_HAR_CAPTURE_INSTALLED__ = true;
  const limit = 65536;
  const clip = (value) => {
    if (value == null) return "";
    if (typeof value !== "string") {
      try { value = JSON.stringify(value); } catch (_) { value = String(value); }
    }
    return value.length > limit ? value.slice(0, limit) : value;
  };
  const remember = (entry) => {
    try {
      const list = window.__VIBIUM_HAR_BODIES__ || [];
      list.push(entry);
      window.__VIBIUM_HAR_BODIES__ = list.slice(-200);
    } catch (_) {}
  };
  const requestInfo = (input, init) => {
    const url = typeof input === "string" ? input : (input && input.url) || "";
    const method = ((init && init.method) || (input && input.method) || "GET").toUpperCase();
    let requestBody = "";
    if (init && "body" in init) requestBody = clip(init.body);
    return { url, method, requestBody };
  };
  if (typeof fetch === "function") {
    const originalFetch = fetch.bind(window);
    window.fetch = async function(input, init) {
      const info = requestInfo(input, init || {});
      const response = await originalFetch(input, init);
      const entry = { url: response.url || info.url, method: info.method, requestBody: info.requestBody, responseMime: response.headers.get("content-type") || "" };
      try {
        entry.responseBody = clip(await response.clone().text());
      } catch (_) {}
      remember(entry);
      return response;
    };
  }
  if (typeof XMLHttpRequest === "function") {
    const originalOpen = XMLHttpRequest.prototype.open;
    const originalSend = XMLHttpRequest.prototype.send;
    XMLHttpRequest.prototype.open = function(method, url) {
      this.__vibiumHar = { method: String(method || "GET").toUpperCase(), url: String(url || "") };
      return originalOpen.apply(this, arguments);
    };
    XMLHttpRequest.prototype.send = function(body) {
      const info = this.__vibiumHar || {};
      info.requestBody = clip(body);
      this.addEventListener("loadend", () => {
        const entry = { url: this.responseURL || info.url || "", method: info.method || "GET", requestBody: info.requestBody || "", responseMime: this.getResponseHeader("content-type") || "" };
        try {
          if (typeof this.responseText === "string") entry.responseBody = clip(this.responseText);
        } catch (_) {}
        remember(entry);
      });
      return originalSend.apply(this, arguments);
    };
  }
})();
`

func (h *Handlers) handleRouteEvent(requestID, url string) {
	if requestID == "" {
		return
	}
	if !h.isURLAllowed(url) {
		_ = h.client.SendCommandNoWait("network.failRequest", map[string]interface{}{"request": requestID})
		return
	}
	for _, rule := range h.routeRules {
		if !matchURLPattern(rule.Pattern, url) {
			continue
		}
		switch rule.Action {
		case "abort":
			_ = h.client.SendCommandNoWait("network.failRequest", map[string]interface{}{"request": requestID})
		case "fulfill":
			params := map[string]interface{}{
				"request":    requestID,
				"statusCode": rule.Status,
			}
			if rule.Body != "" {
				params["body"] = map[string]interface{}{"type": "string", "value": rule.Body}
			}
			headers := map[string]interface{}{}
			for k, v := range rule.Headers {
				headers[k] = v
			}
			if rule.ContentType != "" {
				headers["Content-Type"] = rule.ContentType
			}
			if len(headers) > 0 {
				params["headers"] = convertHeadersToBidiLocal(headers)
			}
			_ = h.client.SendCommandNoWait("network.provideResponse", params)
		default:
			_ = h.client.SendCommandNoWait("network.continueRequest", map[string]interface{}{"request": requestID})
		}
		return
	}
	_ = h.client.SendCommandNoWait("network.continueRequest", map[string]interface{}{"request": requestID})
}

func (h *Handlers) browserVitals(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, err := h.callStringScript(`() => {
		const nav = performance.getEntriesByType("navigation")[0];
		const paints = Object.fromEntries(performance.getEntriesByType("paint").map(p => [p.name, Math.round(p.startTime)]));
		const resources = performance.getEntriesByType("resource");
		const lcpEntries = performance.getEntriesByType("largest-contentful-paint");
		const clsEntries = performance.getEntriesByType("layout-shift").filter(e => !e.hadRecentInput);
		const eventEntries = performance.getEntriesByType("event")
			.filter(e => e.duration > 0)
			.sort((a, b) => b.duration - a.duration);
		const hydrationEntries = performance.getEntriesByType("measure")
			.concat(performance.getEntriesByType("mark"))
			.filter(e => /hydration|hydrate/i.test(e.name));
		const result = {
			url: location.href,
			ttfb: nav ? Math.round(nav.responseStart - nav.requestStart) : null,
			domContentLoaded: nav ? Math.round(nav.domContentLoadedEventEnd) : null,
			load: nav ? Math.round(nav.loadEventEnd) : null,
			fcp: paints["first-contentful-paint"] ?? null,
			lcp: lcpEntries.length ? Math.round(lcpEntries[lcpEntries.length - 1].startTime) : null,
			cls: clsEntries.reduce((sum, e) => sum + e.value, 0),
			inp: eventEntries.length ? Math.round(eventEntries[0].duration) : null,
			reactHydration: hydrationEntries.map((entry) => ({
				name: entry.name,
				startTime: Math.round(entry.startTime),
				duration: Math.round(entry.duration || 0)
			})),
			resourceCount: resources.length,
			transferSize: resources.reduce((sum, r) => sum + (r.transferSize || 0), 0)
		};
		return JSON.stringify(result, null, 2);
	}`, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to collect vitals: %w", err)
	}
	return textResult(text), nil
}

func (h *Handlers) browserReactTree(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, err := h.callStringScript(reactTreeScript(false), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to inspect React tree: %w", err)
	}
	return textResult(text), nil
}

func (h *Handlers) browserReactInspect(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	id, _ := args["fiberId"].(string)
	if id == "" {
		return nil, fmt.Errorf("fiberId is required")
	}
	text, err := h.callStringScript(`(id) => {
		const fibers = window.__vibiumReactFibers;
		if (!fibers || !fibers[id]) {
			return JSON.stringify({error: "fiber not found; run react tree first"}, null, 2);
		}
		const fiber = fibers[id];
		const clean = (value) => {
			try {
				return JSON.parse(JSON.stringify(value, (key, val) => {
					if (key === "_owner" || key === "children" || key === "ref") return undefined;
					if (typeof val === "function") return "[Function " + (val.name || "anonymous") + "]";
					if (typeof val === "symbol") return String(val);
					if (val && typeof val === "object" && val.nodeType) return "[" + val.nodeName + "]";
					return val;
				}));
			} catch {
				return String(value);
			}
		};
		const name = fiber.elementType?.displayName || fiber.type?.displayName || fiber.elementType?.name || fiber.type?.name || fiber.type || "Anonymous";
		return JSON.stringify({
			id,
			name: String(name),
			tag: fiber.tag,
			key: fiber.key,
			props: clean(fiber.memoizedProps),
			state: clean(fiber.memoizedState)
		}, null, 2);
	}`, []map[string]interface{}{{"type": "string", "value": id}})
	if err != nil {
		return nil, fmt.Errorf("failed to inspect React fiber: %w", err)
	}
	return textResult(text), nil
}

func (h *Handlers) browserReactRendersStart(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, err := h.callStringScript(`() => {
		const hook = window.__REACT_DEVTOOLS_GLOBAL_HOOK__;
		if (!hook) return JSON.stringify({error: "React DevTools hook not found"}, null, 2);
		if (hook.__vibiumRenderTracker?.active) {
			return JSON.stringify({status: "already running"}, null, 2);
		}
		const tracker = {
			active: true,
			startedAt: new Date().toISOString(),
			commits: [],
			original: hook.onCommitFiberRoot
		};
		hook.onCommitFiberRoot = function(rendererID, root, priorityLevel, didError) {
			tracker.commits.push({
				time: new Date().toISOString(),
				rendererID,
				didError: Boolean(didError),
				component: root?.current ? String(root.current.elementType?.name || root.current.type?.name || root.current.type || "Root") : "Root"
			});
			if (typeof tracker.original === "function") {
				return tracker.original.apply(this, arguments);
			}
		};
		hook.__vibiumRenderTracker = tracker;
		return JSON.stringify({startedAt: tracker.startedAt}, null, 2);
	}`, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to start React render tracking: %w", err)
	}
	return textResult(text), nil
}

func (h *Handlers) browserReactRendersStop(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, err := h.callStringScript(`() => {
		const hook = window.__REACT_DEVTOOLS_GLOBAL_HOOK__;
		const tracker = hook?.__vibiumRenderTracker;
		if (!hook || !tracker) return JSON.stringify({error: "React render tracking is not running"}, null, 2);
		hook.onCommitFiberRoot = tracker.original;
		delete hook.__vibiumRenderTracker;
		return JSON.stringify({
			startedAt: tracker.startedAt,
			stoppedAt: new Date().toISOString(),
			commitCount: tracker.commits.length,
			commits: tracker.commits
		}, null, 2);
	}`, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to stop React render tracking: %w", err)
	}
	return textResult(text), nil
}

func (h *Handlers) browserReactSuspense(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	text, err := h.callStringScript(reactTreeScript(true), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to inspect React suspense boundaries: %w", err)
	}
	return textResult(text), nil
}

func reactTreeScript(suspenseOnly bool) string {
	filter := "false"
	if suspenseOnly {
		filter = "true"
	}
	return `() => {
		const hook = window.__REACT_DEVTOOLS_GLOBAL_HOOK__;
		const roots = [];
		const fiberById = {};
		let nextId = 1;
		const nameOf = (fiber) => {
			const raw = fiber.elementType?.displayName || fiber.type?.displayName || fiber.elementType?.name || fiber.type?.name || fiber.type;
			if (typeof raw === "string") return raw;
			if (typeof raw === "function") return raw.name || "Anonymous";
			if (typeof raw === "symbol") return String(raw);
			return fiber.tag === 3 ? "Root" : "Anonymous";
		};
		const visit = (fiber, depth, out) => {
			if (!fiber) return;
			const isSuspense = fiber.tag === 13 || nameOf(fiber) === "Suspense";
			const include = !` + filter + ` || isSuspense;
			const id = "r" + nextId++;
			fiberById[id] = fiber;
			if (include) {
				out.push({
					id,
					name: nameOf(fiber),
					tag: fiber.tag,
					depth,
					key: fiber.key || undefined,
					suspense: isSuspense,
					pending: Boolean(fiber.memoizedState)
				});
			}
			let child = fiber.child;
			while (child) {
				visit(child, depth + 1, out);
				child = child.sibling;
			}
		};
		if (hook) {
			const rootSets = hook.getFiberRoots
				? Array.from(hook.renderers.keys()).map((id) => hook.getFiberRoots(id))
				: Array.from(hook._fiberRoots?.values?.() || []);
			for (const set of rootSets) {
				for (const root of set || []) {
					const entries = [];
					visit(root.current || root, 0, entries);
					roots.push(entries);
				}
			}
		}
		if (!roots.length) {
			const seenRoots = new Set();
			const fiberKeyOf = (node) => Object.keys(node).find((key) => key.startsWith("__reactFiber$") || key.startsWith("__reactInternalInstance$"));
			const rootOf = (fiber) => {
				let cur = fiber;
				while (cur && cur.return) cur = cur.return;
				return cur;
			};
			for (const node of document.querySelectorAll("*")) {
				const key = fiberKeyOf(node);
				if (!key || !node[key]) continue;
				const root = rootOf(node[key]);
				if (!root || seenRoots.has(root)) continue;
				seenRoots.add(root);
				const entries = [];
				visit(root, 0, entries);
				roots.push(entries);
			}
		}
		window.__vibiumReactFibers = fiberById;
		return JSON.stringify({
			roots,
			fiberCount: Object.keys(fiberById).length,
			source: hook ? "react-devtools-hook" : "dom-fiber-scan"
		}, null, 2);
	}`
}

func (h *Handlers) browserProfilerStart(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	if h.cdpProfiler != nil {
		return textResult("CDP CPU profiler already running"), nil
	}
	if session, err := h.startCDPProfiler(); err == nil {
		h.cdpProfiler = session
		return textResult("CDP CPU profiler started"), nil
	}
	text, err := h.callStringScript(`() => {
		const state = {
			startedAt: new Date().toISOString(),
			timeOrigin: performance.timeOrigin,
			start: performance.now(),
			longTasks: [],
			events: [],
			observers: []
		};
		if (window.__vibiumProfiler && window.__vibiumProfiler.observers) {
			for (const observer of window.__vibiumProfiler.observers) {
				try { observer.disconnect(); } catch {}
			}
		}
		const addObserver = (type, target) => {
			if (!PerformanceObserver.supportedEntryTypes || !PerformanceObserver.supportedEntryTypes.includes(type)) {
				return false;
			}
			try {
				const observer = new PerformanceObserver((list) => {
					for (const entry of list.getEntries()) {
						target.push({
							name: entry.name,
							entryType: entry.entryType,
							startTime: Math.round(entry.startTime),
							duration: Math.round(entry.duration),
							processingStart: entry.processingStart ? Math.round(entry.processingStart) : undefined,
							processingEnd: entry.processingEnd ? Math.round(entry.processingEnd) : undefined
						});
					}
				});
				observer.observe({type, buffered: true, durationThreshold: 16});
				state.observers.push(observer);
				return true;
			} catch {
				return false;
			}
		};
		state.longTaskSupported = addObserver("longtask", state.longTasks);
		state.eventSupported = addObserver("event", state.events);
		window.__vibiumProfiler = state;
		return JSON.stringify({
			startedAt: state.startedAt,
			longTaskSupported: state.longTaskSupported,
			eventSupported: state.eventSupported
		}, null, 2);
	}`, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to start profiler: %w", err)
	}
	return textResult(text), nil
}

func (h *Handlers) browserProfilerStop(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	if h.cdpProfiler != nil {
		profile, err := h.stopCDPProfiler()
		if err != nil {
			return nil, err
		}
		data, _ := json.MarshalIndent(profile, "", "  ")
		return textResult(string(data)), nil
	}
	text, err := h.callStringScript(`() => {
		const state = window.__vibiumProfiler;
		if (!state) {
			return JSON.stringify({error: "profiler is not running"}, null, 2);
		}
		const end = performance.now();
		for (const observer of state.observers || []) {
			try { observer.disconnect(); } catch {}
		}
		const resources = performance.getEntriesByType("resource").filter((entry) => entry.startTime >= state.start);
		const marks = performance.getEntriesByType("mark").filter((entry) => entry.startTime >= state.start);
		const measures = performance.getEntriesByType("measure").filter((entry) => entry.startTime >= state.start);
		const result = {
			startedAt: state.startedAt,
			stoppedAt: new Date().toISOString(),
			durationMs: Math.round(end - state.start),
			longTasks: state.longTasks,
			events: state.events,
			summary: {
				longTaskCount: state.longTasks.length,
				longTaskDurationMs: state.longTasks.reduce((sum, entry) => sum + (entry.duration || 0), 0),
				eventCount: state.events.length,
				resourceCount: resources.length,
				resourceTransferSize: resources.reduce((sum, entry) => sum + (entry.transferSize || 0), 0)
			},
			resources: resources.map((entry) => ({
				name: entry.name,
				startTime: Math.round(entry.startTime),
				duration: Math.round(entry.duration),
				initiatorType: entry.initiatorType,
				transferSize: entry.transferSize || 0
			})),
			marks: marks.map((entry) => ({name: entry.name, startTime: Math.round(entry.startTime)})),
			measures: measures.map((entry) => ({name: entry.name, startTime: Math.round(entry.startTime), duration: Math.round(entry.duration)}))
		};
		delete window.__vibiumProfiler;
		return JSON.stringify(result, null, 2);
	}`, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to stop profiler: %w", err)
	}
	return textResult(text), nil
}

func (h *Handlers) browserInspect(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	if h.launchResult == nil || h.launchResult.DebuggerAddress == "" {
		return nil, fmt.Errorf("DevTools endpoint is not available for this browser session")
	}
	currentURL := ""
	if result, err := h.browserGetURL(nil); err == nil {
		currentURL = extractToolText(result)
	}
	devtoolsURL, err := h.devToolsURL(currentURL)
	if err != nil {
		return nil, err
	}
	return textResult(devtoolsURL), nil
}

func (h *Handlers) startCDPProfiler() (*cdpProfilerSession, error) {
	wsURL, err := h.devToolsWebSocketURL()
	if err != nil {
		return nil, err
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		return nil, err
	}
	session := &cdpProfilerSession{conn: conn}
	if _, err := session.send("Profiler.enable", nil); err != nil {
		conn.Close()
		return nil, err
	}
	if _, err := session.send("Profiler.start", nil); err != nil {
		conn.Close()
		return nil, err
	}
	return session, nil
}

func (h *Handlers) stopCDPProfiler() (map[string]interface{}, error) {
	session := h.cdpProfiler
	h.cdpProfiler = nil
	if session == nil {
		return nil, fmt.Errorf("CDP CPU profiler is not running")
	}
	defer session.conn.Close()
	msg, err := session.send("Profiler.stop", nil)
	if err != nil {
		return nil, err
	}
	var result struct {
		Result map[string]interface{} `json:"result"`
	}
	if err := json.Unmarshal(msg, &result); err != nil {
		return nil, err
	}
	result.Result["_vibium"] = map[string]interface{}{"profiler": "cdp-cpu"}
	return result.Result, nil
}

func (s *cdpProfilerSession) send(method string, params map[string]interface{}) (json.RawMessage, error) {
	s.id++
	request := map[string]interface{}{"id": s.id, "method": method}
	if params != nil {
		request["params"] = params
	}
	if err := s.conn.WriteJSON(request); err != nil {
		return nil, err
	}
	for {
		var response json.RawMessage
		if err := s.conn.ReadJSON(&response); err != nil {
			return nil, err
		}
		var envelope struct {
			ID    int             `json:"id"`
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(response, &envelope); err != nil {
			return nil, err
		}
		if envelope.ID != s.id {
			continue
		}
		if len(envelope.Error) > 0 {
			return nil, fmt.Errorf("CDP error: %s", string(envelope.Error))
		}
		return response, nil
	}
}

func (h *Handlers) devToolsURL(currentURL string) (string, error) {
	addr := h.launchResult.DebuggerAddress
	resp, err := http.Get("http://" + addr + "/json/list")
	if err != nil {
		return "", fmt.Errorf("failed to query DevTools targets: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to query DevTools targets: HTTP %d", resp.StatusCode)
	}
	var targets []struct {
		Type                string `json:"type"`
		URL                 string `json:"url"`
		DevtoolsFrontendURL string `json:"devtoolsFrontendUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return "", fmt.Errorf("failed to decode DevTools targets: %w", err)
	}
	for _, target := range targets {
		if target.Type == "page" && target.URL == currentURL && target.DevtoolsFrontendURL != "" {
			return normalizeDevToolsURL(addr, target.DevtoolsFrontendURL), nil
		}
	}
	for _, target := range targets {
		if target.Type == "page" && target.DevtoolsFrontendURL != "" {
			return normalizeDevToolsURL(addr, target.DevtoolsFrontendURL), nil
		}
	}
	return "", fmt.Errorf("no inspectable page target found")
}

func (h *Handlers) devToolsWebSocketURL() (string, error) {
	if h.launchResult == nil || h.launchResult.DebuggerAddress == "" {
		return "", fmt.Errorf("DevTools endpoint is not available for this browser session")
	}
	currentURL := ""
	if result, err := h.browserGetURL(nil); err == nil {
		currentURL = extractToolText(result)
	}
	addr := h.launchResult.DebuggerAddress
	resp, err := http.Get("http://" + addr + "/json/list")
	if err != nil {
		return "", fmt.Errorf("failed to query DevTools targets: %w", err)
	}
	defer resp.Body.Close()
	var targets []struct {
		Type                 string `json:"type"`
		URL                  string `json:"url"`
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return "", err
	}
	for _, target := range targets {
		if target.Type == "page" && target.URL == currentURL && target.WebSocketDebuggerURL != "" {
			return target.WebSocketDebuggerURL, nil
		}
	}
	for _, target := range targets {
		if target.Type == "page" && target.WebSocketDebuggerURL != "" {
			return target.WebSocketDebuggerURL, nil
		}
	}
	return "", fmt.Errorf("no inspectable page target found")
}

func normalizeDevToolsURL(addr, raw string) string {
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	return "http://" + addr + raw
}

func extractToolText(result *ToolsCallResult) string {
	if result == nil {
		return ""
	}
	for _, content := range result.Content {
		if content.Type == "text" {
			return content.Text
		}
	}
	return ""
}

func (h *Handlers) callStringScript(fn string, args []map[string]interface{}) (string, error) {
	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return "", err
	}
	if args == nil {
		args = []map[string]interface{}{}
	}
	resp, err := s.SendBidiCommand("script.callFunction", map[string]interface{}{
		"functionDeclaration": fn,
		"target":              map[string]interface{}{"context": ctx},
		"arguments":           args,
		"awaitPromise":        true,
		"resultOwnership":     "root",
	})
	if err != nil {
		return "", err
	}
	var result struct {
		Result struct {
			Result struct {
				Type  string `json:"type"`
				Value string `json:"value"`
			} `json:"result"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return "", err
	}
	return result.Result.Result.Value, nil
}

// browserGetHTML returns the HTML content of the page or an element.
func (h *Handlers) browserGetHTML(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	outer, _ := args["outer"].(bool)

	var html string
	if selector, ok := args["selector"].(string); ok && selector != "" {
		selector = h.resolveSelector(selector)
		ep := api.ElementParams{Selector: selector}
		if outer {
			html, err = api.GetOuterHTML(s, ctx, ep)
		} else {
			html, err = api.GetInnerHTML(s, ctx, ep)
		}
	} else {
		html, err = api.GetContent(s, ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get HTML: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: html,
		}},
	}, nil
}

// browserFindAll finds all elements matching a CSS selector.
func (h *Handlers) browserFindAll(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	limit := 10
	if l, ok := args["limit"].(float64); ok {
		limit = int(l)
	}

	// Use JS to find elements and generate selectors + labels
	findAllScript := `(selector, limit) => {
		` + GetSelectorJS() + `
		` + GetLabelJS() + `
		const els = document.querySelectorAll(selector);
		const results = [];
		const n = Math.min(els.length, limit);
		for (let i = 0; i < n; i++) {
			const el = els[i];
			results.push({ selector: getSelector(el), label: getLabel(el) });
		}
		return JSON.stringify(results);
	}`
	result, err := h.client.CallFunction("", findAllScript, []interface{}{selector, limit})
	if err != nil {
		return nil, fmt.Errorf("failed to find elements: %w", err)
	}

	var elements []struct {
		Selector string `json:"selector"`
		Label    string `json:"label"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprintf("%v", result)), &elements); err != nil {
		return nil, fmt.Errorf("failed to parse find-all results: %w", err)
	}

	// Build ref map and output
	h.refMap = make(map[string]string)
	var lines []string
	for i, el := range elements {
		ref := fmt.Sprintf("@e%d", i+1)
		h.refMap[ref] = el.Selector
		lines = append(lines, fmt.Sprintf("%s %s", ref, el.Label))
	}

	text := strings.Join(lines, "\n")
	if text == "" {
		text = "No elements found"
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: text,
		}},
	}, nil
}

// browserWait waits for an element to reach a specified state.
func (h *Handlers) browserWait(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	state := "attached"
	if s, ok := args["state"].(string); ok && s != "" {
		state = s
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	ep := api.ElementParams{
		Selector: selector,
		Timeout:  api.DefaultTimeout,
	}
	if t, ok := args["timeout"].(float64); ok {
		ep.Timeout = time.Duration(t) * time.Millisecond
	}

	switch state {
	case "attached":
		if _, err := api.ResolveElement(s, ctx, ep); err != nil {
			return nil, err
		}
	case "visible":
		if err := api.WaitForVisible(s, ctx, ep); err != nil {
			return nil, err
		}
	case "hidden":
		if err := api.WaitForHidden(s, ctx, ep); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("invalid state: %q (use \"attached\", \"visible\", or \"hidden\")", state)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Element %q reached state: %s", selector, state),
		}},
	}, nil
}

// browserGetText returns the text content of the page or an element.
func (h *Handlers) browserGetText(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	var text string
	if selector, ok := args["selector"].(string); ok && selector != "" {
		selector = h.resolveSelector(selector)
		text, err = api.GetInnerText(s, ctx, api.ElementParams{Selector: selector})
	} else {
		text, err = api.EvalSimpleScript(s, ctx, "() => document.body.innerText")
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get text: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: text,
		}},
	}, nil
}

// browserGetURL returns the current page URL.
func (h *Handlers) browserGetURL(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	url, err := api.GetURL(s, ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get URL: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: url,
		}},
	}, nil
}

// browserGetTitle returns the current page title.
func (h *Handlers) browserGetTitle(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	title, err := api.GetTitle(s, ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get title: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: title,
		}},
	}, nil
}

// browserConsole returns buffered page console messages and clears them.
func (h *Handlers) browserConsole(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	if err := h.drainEvents(); err != nil {
		return nil, err
	}

	clearOnly, _ := args["clear"].(bool)
	messages := h.consoleBuffer
	h.consoleBuffer = nil

	if clearOnly {
		return textResult("Cleared console messages"), nil
	}
	if len(messages) == 0 {
		return textResult("No console messages"), nil
	}

	var b strings.Builder
	for i, msg := range messages {
		if i > 0 {
			b.WriteByte('\n')
		}
		typ := msg.Type
		if typ == "" {
			typ = "log"
		}
		fmt.Fprintf(&b, "%s %s", typ, msg.Text)
	}
	return textResult(b.String()), nil
}

// browserErrors returns buffered uncaught page errors and clears them.
func (h *Handlers) browserErrors(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}
	if err := h.drainEvents(); err != nil {
		return nil, err
	}

	clearOnly, _ := args["clear"].(bool)
	errors := h.errorBuffer
	h.errorBuffer = nil

	if clearOnly {
		return textResult("Cleared page errors"), nil
	}
	if len(errors) == 0 {
		return textResult("No page errors"), nil
	}

	var b strings.Builder
	for i, err := range errors {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(err.Message)
	}
	return textResult(b.String()), nil
}

// pageClockInstall installs a fake clock on the page.
func (h *Handlers) pageClockInstall(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	_, err = api.EvalSimpleScript(s, ctx, api.ClockScript)
	if err != nil {
		return nil, fmt.Errorf("failed to install clock: %w", err)
	}

	if timeVal, ok := args["time"].(float64); ok {
		script := fmt.Sprintf("() => { window.__vibiumClock.setSystemTime(%v); return 'ok'; }", timeVal)
		if _, err := api.EvalSimpleScript(s, ctx, script); err != nil {
			return nil, fmt.Errorf("failed to set initial time: %w", err)
		}
	}

	if tz, ok := args["timezone"].(string); ok && tz != "" {
		if err := api.SetTimezone(s, ctx, tz); err != nil {
			return nil, fmt.Errorf("failed to set timezone: %w", err)
		}
	}

	return &ToolsCallResult{
		Content: []Content{{Type: "text", Text: "Clock installed"}},
	}, nil
}

// pageClockFastForward fast-forwards the fake clock.
func (h *Handlers) pageClockFastForward(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	ticks, ok := args["ticks"].(float64)
	if !ok {
		return nil, fmt.Errorf("ticks is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	script := fmt.Sprintf("() => { window.__vibiumClock.fastForward(%v); return 'ok'; }", ticks)
	if _, err := api.EvalSimpleScript(s, ctx, script); err != nil {
		return nil, fmt.Errorf("clock.fastForward failed: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{Type: "text", Text: fmt.Sprintf("Fast-forwarded %v ms", ticks)}},
	}, nil
}

// pageClockRunFor advances the fake clock, firing all callbacks.
func (h *Handlers) pageClockRunFor(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	ticks, ok := args["ticks"].(float64)
	if !ok {
		return nil, fmt.Errorf("ticks is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	script := fmt.Sprintf("() => { window.__vibiumClock.runFor(%v); return 'ok'; }", ticks)
	if _, err := api.EvalSimpleScript(s, ctx, script); err != nil {
		return nil, fmt.Errorf("clock.runFor failed: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{Type: "text", Text: fmt.Sprintf("Ran for %v ms", ticks)}},
	}, nil
}

// pageClockPauseAt pauses the fake clock at a specific time.
func (h *Handlers) pageClockPauseAt(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	timeVal, ok := args["time"].(float64)
	if !ok {
		return nil, fmt.Errorf("time is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	script := fmt.Sprintf("() => { window.__vibiumClock.pauseAt(%v); return 'ok'; }", timeVal)
	if _, err := api.EvalSimpleScript(s, ctx, script); err != nil {
		return nil, fmt.Errorf("clock.pauseAt failed: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{Type: "text", Text: fmt.Sprintf("Paused at %v", timeVal)}},
	}, nil
}

// pageClockResume resumes real-time progression.
func (h *Handlers) pageClockResume(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if _, err := api.EvalSimpleScript(s, ctx, "() => { window.__vibiumClock.resume(); return 'ok'; }"); err != nil {
		return nil, fmt.Errorf("clock.resume failed: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{Type: "text", Text: "Clock resumed"}},
	}, nil
}

// pageClockSetFixedTime freezes Date.now() at a value.
func (h *Handlers) pageClockSetFixedTime(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	timeVal, ok := args["time"].(float64)
	if !ok {
		return nil, fmt.Errorf("time is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	script := fmt.Sprintf("() => { window.__vibiumClock.setFixedTime(%v); return 'ok'; }", timeVal)
	if _, err := api.EvalSimpleScript(s, ctx, script); err != nil {
		return nil, fmt.Errorf("clock.setFixedTime failed: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{Type: "text", Text: fmt.Sprintf("Fixed time set to %v", timeVal)}},
	}, nil
}

// pageClockSetSystemTime sets Date.now() without triggering timers.
func (h *Handlers) pageClockSetSystemTime(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	timeVal, ok := args["time"].(float64)
	if !ok {
		return nil, fmt.Errorf("time is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	script := fmt.Sprintf("() => { window.__vibiumClock.setSystemTime(%v); return 'ok'; }", timeVal)
	if _, err := api.EvalSimpleScript(s, ctx, script); err != nil {
		return nil, fmt.Errorf("clock.setSystemTime failed: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{Type: "text", Text: fmt.Sprintf("System time set to %v", timeVal)}},
	}, nil
}

// pageClockSetTimezone overrides or resets the browser timezone.
func (h *Handlers) pageClockSetTimezone(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	tz, _ := args["timezone"].(string)

	if tz == "" {
		if err := api.ClearTimezone(s, ctx); err != nil {
			return nil, fmt.Errorf("failed to clear timezone: %w", err)
		}
		return &ToolsCallResult{
			Content: []Content{{Type: "text", Text: "Timezone reset to system default"}},
		}, nil
	}

	if err := api.SetTimezone(s, ctx, tz); err != nil {
		return nil, fmt.Errorf("failed to set timezone: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{Type: "text", Text: fmt.Sprintf("Timezone set to %s", tz)}},
	}, nil
}

// pollCallFunction polls a JS function until it returns a non-null/non-empty result.
func pollCallFunction(h *Handlers, script string, args []interface{}, timeout time.Duration) (interface{}, error) {
	deadline := time.Now().Add(timeout)
	interval := 100 * time.Millisecond

	for {
		result, err := h.client.CallFunction("", script, args)
		if err == nil && result != nil {
			s := fmt.Sprintf("%v", result)
			if s != "" && s != "null" && s != "<nil>" {
				return result, nil
			}
		}

		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timeout after %s", timeout)
		}

		time.Sleep(interval)
	}
}

// browserFill clears an input field and types new text.
func (h *Handlers) browserFill(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	value, _ := args["value"].(string)
	if value == "" {
		// Fall back to "text" for backwards compatibility with MCP clients
		value, _ = args["text"].(string)
	}
	if value == "" {
		return nil, fmt.Errorf("value is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.Fill(s, ctx, api.ElementParams{Selector: selector}, value); err != nil {
		return nil, fmt.Errorf("failed to fill: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Filled %q into %s", value, selector),
		}},
	}, nil
}

// browserPress presses a key on a specific element or the focused element.
func (h *Handlers) browserPress(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	key, ok := args["key"].(string)
	if !ok || key == "" {
		return nil, fmt.Errorf("key is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	// If selector given, click to focus first then press key
	if selector, ok := args["selector"].(string); ok && selector != "" {
		selector = h.resolveSelector(selector)
		if err := api.PressOn(s, ctx, api.ElementParams{Selector: selector}, key); err != nil {
			return nil, fmt.Errorf("failed to press key: %w", err)
		}
	} else {
		if err := api.PressKey(s, ctx, key); err != nil {
			return nil, fmt.Errorf("failed to press key: %w", err)
		}
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Pressed %s", key),
		}},
	}, nil
}

// browserBack navigates back in history.
func (h *Handlers) browserBack(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.GoBack(s, ctx); err != nil {
		return nil, fmt.Errorf("failed to go back: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: "Navigated back",
		}},
	}, nil
}

// browserForward navigates forward in history.
func (h *Handlers) browserForward(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.GoForward(s, ctx); err != nil {
		return nil, fmt.Errorf("failed to go forward: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: "Navigated forward",
		}},
	}, nil
}

// browserReload reloads the current page.
func (h *Handlers) browserReload(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.Reload(s, ctx, "complete"); err != nil {
		return nil, fmt.Errorf("failed to reload: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: "Page reloaded",
		}},
	}, nil
}

// browserGetValue gets the current value of a form element.
func (h *Handlers) browserGetValue(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	value, err := api.GetValue(s, ctx, api.ElementParams{Selector: selector})
	if err != nil {
		return nil, fmt.Errorf("failed to get value: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: value,
		}},
	}, nil
}

// browserGetAttribute gets an HTML attribute value from an element.
func (h *Handlers) browserGetAttribute(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	attribute, ok := args["attribute"].(string)
	if !ok || attribute == "" {
		return nil, fmt.Errorf("attribute is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	value, err := api.GetAttribute(s, ctx, api.ElementParams{Selector: selector}, attribute)
	if err != nil {
		return nil, fmt.Errorf("failed to get attribute: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: value,
		}},
	}, nil
}

// browserIsVisible checks if an element is visible on the page.
func (h *Handlers) browserIsVisible(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	visible, err := api.IsVisible(s, ctx, api.ElementParams{Selector: selector})
	if err != nil {
		// Element not found or error — return false, not an error
		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: "false",
			}},
		}, nil
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("%v", visible),
		}},
	}, nil
}

// browserCheck checks a checkbox or radio button (idempotent).
func (h *Handlers) browserCheck(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	toggled, err := api.Check(s, ctx, api.ElementParams{Selector: selector})
	if err != nil {
		return nil, fmt.Errorf("failed to check: %w", err)
	}

	msg := fmt.Sprintf("Checked %s", selector)
	if !toggled {
		msg = fmt.Sprintf("Already checked: %s", selector)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: msg,
		}},
	}, nil
}

// browserUncheck unchecks a checkbox (idempotent).
func (h *Handlers) browserUncheck(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	toggled, err := api.Uncheck(s, ctx, api.ElementParams{Selector: selector})
	if err != nil {
		return nil, fmt.Errorf("failed to uncheck: %w", err)
	}

	msg := fmt.Sprintf("Unchecked %s", selector)
	if !toggled {
		msg = fmt.Sprintf("Already unchecked: %s", selector)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: msg,
		}},
	}, nil
}

// browserScrollIntoView scrolls an element into view.
func (h *Handlers) browserScrollIntoView(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.ScrollIntoView(s, ctx, api.ElementParams{Selector: selector}); err != nil {
		return nil, fmt.Errorf("failed to scroll into view: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Scrolled %s into view", selector),
		}},
	}, nil
}

// browserWaitForURL waits until the page URL contains a pattern.
func (h *Handlers) browserWaitForURL(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	pattern, ok := args["pattern"].(string)
	if !ok || pattern == "" {
		return nil, fmt.Errorf("pattern is required")
	}

	timeout := api.DefaultTimeout
	if t, ok := args["timeout"].(float64); ok {
		timeout = time.Duration(t) * time.Millisecond
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	url, err := api.WaitForURL(s, ctx, pattern, timeout)
	if err != nil {
		return nil, err
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("URL matches pattern %q: %s", pattern, url),
		}},
	}, nil
}

// browserWaitForLoad waits until document.readyState is "complete".
func (h *Handlers) browserWaitForLoad(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	timeout := api.DefaultTimeout
	if t, ok := args["timeout"].(float64); ok {
		timeout = time.Duration(t) * time.Millisecond
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.WaitForLoad(s, ctx, "complete", timeout); err != nil {
		return nil, err
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: "Page loaded (readyState: complete)",
		}},
	}, nil
}

// browserSleep pauses execution for a specified number of milliseconds.
func (h *Handlers) browserSleep(args map[string]interface{}) (*ToolsCallResult, error) {
	ms, ok := args["ms"].(float64)
	if !ok || ms <= 0 {
		return nil, fmt.Errorf("ms is required and must be positive")
	}

	// Cap at 30 seconds
	if ms > 30000 {
		ms = 30000
	}

	time.Sleep(time.Duration(ms) * time.Millisecond)

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Slept for %v ms", ms),
		}},
	}, nil
}

// ensureBrowser checks that a browser session is active.
// If no browser is running, it auto-launches one (lazy launch).
func (h *Handlers) ensureBrowser() error {
	if h.client == nil {
		_, err := h.browserLaunch(map[string]interface{}{})
		if err != nil {
			return fmt.Errorf("auto-launch failed: %w", err)
		}
	}
	return nil
}

func (h *Handlers) enableEventBuffering() error {
	h.client.SetEventHandler(h.handleBidiEvent)
	_, err := h.client.SendCommand("session.subscribe", map[string]interface{}{
		"events": []string{
			"log.entryAdded",
			"browsingContext.userPromptOpened",
			"network.beforeRequestSent",
			"network.responseCompleted",
			"network.fetchError",
		},
	})
	return err
}

func (h *Handlers) drainEvents() error {
	_, err := h.client.SendCommand("browsingContext.getTree", map[string]interface{}{})
	if err != nil {
		return fmt.Errorf("failed to drain browser events: %w", err)
	}
	return nil
}

func (h *Handlers) handleBidiEvent(msg string) {
	if h.recorder != nil && h.recorder.IsRecording() {
		h.recorder.RecordBidiEvent(msg)
	}

	var event struct {
		Method string `json:"method"`
		Params struct {
			Type         string `json:"type"`
			Method       string `json:"method"`
			Text         string `json:"text"`
			Context      string `json:"context"`
			Message      string `json:"message"`
			DefaultValue string `json:"defaultValue"`
			Request      struct {
				Request string          `json:"request"`
				URL     string          `json:"url"`
				Method  string          `json:"method"`
				Headers []bidiHeaderRaw `json:"headers"`
			} `json:"request"`
			Initiator struct {
				Type string `json:"type"`
			} `json:"initiator"`
			ResponseData struct {
				Status  int             `json:"status"`
				Headers []bidiHeaderRaw `json:"headers"`
			} `json:"responseData"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(msg), &event); err != nil {
		return
	}
	switch event.Method {
	case "network.beforeRequestSent", "network.responseCompleted", "network.fetchError":
		if event.Method == "network.beforeRequestSent" {
			h.handleRouteEvent(event.Params.Request.Request, event.Params.Request.URL)
		}
		h.networkBuffer = append(h.networkBuffer, networkEntry{
			Event:           event.Method,
			RequestID:       event.Params.Request.Request,
			URL:             event.Params.Request.URL,
			Method:          event.Params.Request.Method,
			Type:            event.Params.Initiator.Type,
			Status:          event.Params.ResponseData.Status,
			Time:            time.Now().Format(time.RFC3339Nano),
			RequestHeaders:  convertBidiHeaders(event.Params.Request.Headers),
			ResponseHeaders: convertBidiHeaders(event.Params.ResponseData.Headers),
		})
		if len(h.networkBuffer) > 500 {
			h.networkBuffer = h.networkBuffer[len(h.networkBuffer)-500:]
		}
	case "log.entryAdded":
	case "browsingContext.userPromptOpened":
		warning := "Auto-accepted by Vibium. Use dialog pending to inspect recent dialogs."
		h.dialogBuffer = append(h.dialogBuffer, dialogEntry{
			Type:         event.Params.Type,
			Message:      event.Params.Message,
			DefaultValue: event.Params.DefaultValue,
			Warning:      warning,
			Time:         time.Now().Format(time.RFC3339Nano),
		})
		if len(h.dialogBuffer) > 50 {
			h.dialogBuffer = h.dialogBuffer[len(h.dialogBuffer)-50:]
		}
		if event.Params.Context != "" {
			_ = h.client.SendCommandNoWait("browsingContext.handleUserPrompt", map[string]interface{}{
				"context": event.Params.Context,
				"accept":  true,
			})
		}
	default:
		return
	}

	switch event.Params.Type {
	case "console":
		typ := event.Params.Method
		if typ == "" {
			typ = "log"
		}
		h.consoleBuffer = append(h.consoleBuffer, consoleEntry{
			Type: typ,
			Text: event.Params.Text,
		})
	case "javascript":
		text := event.Params.Text
		if text == "" {
			text = "Unknown error"
		}
		h.errorBuffer = append(h.errorBuffer, pageErrorEntry{Message: text})
	}
}

func textResult(text string) *ToolsCallResult {
	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: text,
		}},
	}
}

func stringArg(args map[string]interface{}, key string) string {
	value, _ := args[key].(string)
	return value
}

func matchURLPattern(pattern, url string) bool {
	if pattern == "" || pattern == "**" || pattern == "*" {
		return true
	}
	if strings.Contains(pattern, "*") {
		parts := strings.Split(pattern, "*")
		pos := 0
		for _, part := range parts {
			if part == "" {
				continue
			}
			idx := strings.Index(url[pos:], part)
			if idx < 0 {
				return false
			}
			pos += idx + len(part)
		}
		return true
	}
	return strings.Contains(url, pattern)
}

func (h *Handlers) isURLAllowed(raw string) bool {
	if len(h.allowedDomains) == 0 || raw == "" {
		return true
	}
	if strings.HasPrefix(raw, "data:") || strings.HasPrefix(raw, "about:") || strings.HasPrefix(raw, "blob:") {
		return true
	}
	host := raw
	if idx := strings.Index(host, "://"); idx >= 0 {
		host = host[idx+3:]
	}
	if idx := strings.IndexAny(host, "/?#"); idx >= 0 {
		host = host[:idx]
	}
	if idx := strings.LastIndex(host, "@"); idx >= 0 {
		host = host[idx+1:]
	}
	if idx := strings.LastIndex(host, ":"); idx >= 0 {
		host = host[:idx]
	}
	host = strings.ToLower(host)
	for _, domain := range h.allowedDomains {
		domain = strings.ToLower(strings.TrimSpace(domain))
		domain = strings.TrimPrefix(domain, "http://")
		domain = strings.TrimPrefix(domain, "https://")
		if idx := strings.IndexAny(domain, "/:"); idx >= 0 {
			domain = domain[:idx]
		}
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func convertHeadersToBidiLocal(headers map[string]interface{}) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(headers))
	for name, value := range headers {
		out = append(out, map[string]interface{}{
			"name": name,
			"value": map[string]interface{}{
				"type":  "string",
				"value": fmt.Sprintf("%v", value),
			},
		})
	}
	return out
}

type bidiHeaderRaw struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

func convertBidiHeaders(headers []bidiHeaderRaw) []harHeader {
	out := make([]harHeader, 0, len(headers))
	for _, header := range headers {
		value := decodeBidiHeaderValue(header.Value)
		if header.Name != "" {
			out = append(out, harHeader{Name: header.Name, Value: value})
		}
	}
	return out
}

func decodeBidiHeaderValue(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return asString
	}
	var asObject struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &asObject); err == nil {
		return asObject.Value
	}
	return string(raw)
}

func buildHAR(events []networkEntry) map[string]interface{} {
	entriesByID := map[string]map[string]interface{}{}
	var ordered []map[string]interface{}
	for _, event := range events {
		id := event.RequestID
		if id == "" {
			id = event.URL
		}
		entry := entriesByID[id]
		if entry == nil {
			entry = map[string]interface{}{
				"startedDateTime": event.Time,
				"time":            0,
				"request": map[string]interface{}{
					"method":      event.Method,
					"url":         event.URL,
					"httpVersion": "HTTP/1.1",
					"headers":     []interface{}{},
					"queryString": []interface{}{},
					"cookies":     []interface{}{},
					"headersSize": -1,
					"bodySize":    -1,
				},
				"response": map[string]interface{}{
					"status":      0,
					"statusText":  "",
					"httpVersion": "HTTP/1.1",
					"headers":     []interface{}{},
					"cookies":     []interface{}{},
					"content":     map[string]interface{}{"size": -1, "mimeType": ""},
					"redirectURL": "",
					"headersSize": -1,
					"bodySize":    -1,
				},
				"cache":   map[string]interface{}{},
				"timings": map[string]interface{}{"send": 0, "wait": 0, "receive": 0},
				"_vibium": map[string]interface{}{"requestId": event.RequestID, "type": event.Type},
			}
			entriesByID[id] = entry
			ordered = append(ordered, entry)
		}
		if event.Status != 0 {
			if response, ok := entry["response"].(map[string]interface{}); ok {
				response["status"] = event.Status
			}
		}
		if len(event.RequestHeaders) > 0 {
			if request, ok := entry["request"].(map[string]interface{}); ok {
				request["headers"] = harHeadersToList(event.RequestHeaders)
			}
		}
		if len(event.ResponseHeaders) > 0 {
			if response, ok := entry["response"].(map[string]interface{}); ok {
				response["headers"] = harHeadersToList(event.ResponseHeaders)
			}
		}
		if event.RequestBody != "" {
			if request, ok := entry["request"].(map[string]interface{}); ok {
				request["postData"] = map[string]interface{}{
					"mimeType": "",
					"text":     event.RequestBody,
				}
				request["bodySize"] = len(event.RequestBody)
			}
		}
		if event.ResponseBody != "" {
			if response, ok := entry["response"].(map[string]interface{}); ok {
				mimeType := event.ResponseMime
				if mimeType == "" {
					mimeType = firstHeaderValue(event.ResponseHeaders, "content-type")
				}
				response["content"] = map[string]interface{}{
					"size":     len(event.ResponseBody),
					"mimeType": mimeType,
					"text":     event.ResponseBody,
				}
				response["bodySize"] = len(event.ResponseBody)
			}
		}
	}
	return map[string]interface{}{
		"log": map[string]interface{}{
			"version": "1.2",
			"creator": map[string]interface{}{
				"name":    "Vibium",
				"version": "dev",
			},
			"entries": ordered,
		},
	}
}

func harHeadersToList(headers []harHeader) []map[string]string {
	out := make([]map[string]string, 0, len(headers))
	for _, header := range headers {
		out = append(out, map[string]string{"name": header.Name, "value": header.Value})
	}
	return out
}

func firstHeaderValue(headers []harHeader, name string) string {
	for _, header := range headers {
		if strings.EqualFold(header.Name, name) {
			return header.Value
		}
	}
	return ""
}

// resolveRefsInArgs returns a copy of args with any @ref selector resolved
// to the real CSS selector, so traces show meaningful selectors.
func (h *Handlers) resolveRefsInArgs(args map[string]interface{}) map[string]interface{} {
	sel, ok := args["selector"].(string)
	if !ok || !strings.HasPrefix(sel, "@e") {
		return args
	}
	resolved := h.resolveSelector(sel)
	if resolved == sel {
		return args
	}
	cp := make(map[string]interface{}, len(args))
	for k, v := range args {
		cp[k] = v
	}
	cp["selector"] = resolved
	return cp
}

// resolveSelector resolves @ref selectors to CSS selectors from the refMap.
func (h *Handlers) resolveSelector(selector string) string {
	if strings.HasPrefix(selector, "@e") {
		if resolved, ok := h.refMap[selector]; ok {
			return resolved
		}
	}
	return selector
}

// GetSelectorJS returns the JS getSelector(el) function body that generates unique CSS selectors.
func GetSelectorJS() string {
	return `function getSelector(el) {
			if (el.id) return '#' + CSS.escape(el.id);
			const parts = [];
			let cur = el;
			while (cur && cur !== document.body && cur !== document.documentElement) {
				let seg = cur.tagName.toLowerCase();
				if (cur.id) {
					parts.unshift('#' + CSS.escape(cur.id));
					break;
				}
				const parent = cur.parentElement;
				if (parent) {
					const siblings = Array.from(parent.children).filter(c => c.tagName === cur.tagName);
					if (siblings.length > 1) {
						const idx = siblings.indexOf(cur) + 1;
						seg += ':nth-of-type(' + idx + ')';
					}
				}
				parts.unshift(seg);
				cur = parent;
			}
			if (parts.length === 0) return el.tagName.toLowerCase();
			if (!parts[0].startsWith('#')) parts.unshift('body');
			return parts.join(' > ');
		}`
}

// GetLabelJS returns the JS getLabel(el) function body that generates descriptive labels.
func GetLabelJS() string {
	return `function getLabel(el) {
			const tag = el.tagName.toLowerCase();
			const type = el.getAttribute('type');
			let desc = '[' + tag;
			if (type) desc += ' type="' + type + '"';
			desc += ']';

			const ariaLabel = el.getAttribute('aria-label');
			if (ariaLabel) return desc + ' "' + ariaLabel.substring(0, 60) + '"';

			const placeholder = el.getAttribute('placeholder');
			if (placeholder) return desc + ' placeholder="' + placeholder.substring(0, 60) + '"';

			const title = el.getAttribute('title');
			if (title) return desc + ' title="' + title.substring(0, 60) + '"';

			const text = (el.textContent || '').trim().substring(0, 60);
			if (text) return desc + ' "' + text + '"';

			const name = el.getAttribute('name');
			if (name) return desc + ' name="' + name + '"';

			const src = el.getAttribute('src');
			if (src) return desc + ' src="' + src.substring(0, 60) + '"';

			return desc;
		}`
}

// mapScript returns the JS function that maps interactive elements with refs.
// When a selector is provided, only elements within the matching subtree are returned.
func mapScript() string {
	return `(scopeSelector, includeURLs, depth) => {
		` + GetSelectorJS() + `
		` + GetLabelJS() + `

		const interactive = 'a[href], button, input, textarea, select, [role="button"], [role="link"], [role="checkbox"], [role="radio"], [role="tab"], [role="menuitem"], [role="switch"], [onclick], [tabindex]:not([tabindex="-1"]), summary, details';

		const root = scopeSelector ? document.querySelector(scopeSelector) : document;
		if (!root) return JSON.stringify([]);
		const els = root.querySelectorAll(interactive);
		const results = [];
		const seen = new Set();

		for (const el of els) {
			const style = window.getComputedStyle(el);
			if (style.display === 'none' || style.visibility === 'hidden' || el.offsetWidth === 0) continue;

			const sel = getSelector(el);
			if (seen.has(sel)) continue;
			seen.add(sel);

			let url = "";
			if (includeURLs) url = el.href || el.src || el.action || "";
			let label = getLabel(el);
			if (depth > 0) {
				const parts = [];
				let node = el.parentElement;
				for (let i = 0; node && i < depth; i++, node = node.parentElement) {
					parts.unshift(node.tagName.toLowerCase() + (node.id ? "#" + node.id : ""));
				}
				if (parts.length) label = parts.join(" > ") + " > " + label;
			}
			results.push({ selector: sel, label, url });
		}

		return JSON.stringify(results);
	}`
}

// browserMap maps interactive elements with @refs.
func (h *Handlers) browserMap(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	var scopeSelector interface{}
	if sel, ok := args["selector"].(string); ok && sel != "" {
		scopeSelector = sel
	}
	includeURLs, _ := args["urls"].(bool)
	compact, _ := args["compact"].(bool)
	format, _ := args["format"].(string)
	depth := 0
	if d, ok := args["depth"].(float64); ok {
		depth = int(d)
	}
	result, err := h.client.CallFunction("", mapScript(), []interface{}{scopeSelector, includeURLs, depth})
	if err != nil {
		return nil, fmt.Errorf("failed to map elements: %w", err)
	}

	resultStr := fmt.Sprintf("%v", result)

	var elements []struct {
		Selector string `json:"selector"`
		Label    string `json:"label"`
		URL      string `json:"url"`
	}
	if err := json.Unmarshal([]byte(resultStr), &elements); err != nil {
		return nil, fmt.Errorf("failed to parse map results: %w", err)
	}

	// Build ref map and output
	h.refMap = make(map[string]string)
	var lines []string
	var structured []map[string]string
	for i, el := range elements {
		ref := fmt.Sprintf("@e%d", i+1)
		h.refMap[ref] = el.Selector
		structured = append(structured, map[string]string{
			"ref":      ref,
			"selector": el.Selector,
			"label":    el.Label,
			"url":      el.URL,
		})
		if compact {
			if includeURLs && el.URL != "" {
				lines = append(lines, fmt.Sprintf("%s %s", ref, el.URL))
			} else {
				lines = append(lines, fmt.Sprintf("%s %s", ref, el.Selector))
			}
		} else if includeURLs && el.URL != "" {
			lines = append(lines, fmt.Sprintf("%s %s url=%q", ref, el.Label, el.URL))
		} else {
			lines = append(lines, fmt.Sprintf("%s %s", ref, el.Label))
		}
	}

	if format == "json" {
		data, _ := json.MarshalIndent(structured, "", "  ")
		output := string(data)
		h.lastMap = output
		return textResult(output), nil
	}

	output := strings.Join(lines, "\n")
	if output == "" {
		output = "No interactive elements found"
	}
	h.lastMap = output

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: output,
		}},
	}, nil
}

// browserDiffMap compares current page state vs last map.
func (h *Handlers) browserDiffMap(args map[string]interface{}) (*ToolsCallResult, error) {
	if h.lastMap == "" {
		return nil, fmt.Errorf("no previous map to diff against — run browser_map first")
	}

	// Get current map
	prevMap := h.lastMap
	_, err := h.browserMap(args)
	if err != nil {
		return nil, err
	}
	currentMap := h.lastMap

	// Simple line-based diff
	prevLines := strings.Split(prevMap, "\n")
	currLines := strings.Split(currentMap, "\n")

	prevSet := make(map[string]bool)
	for _, l := range prevLines {
		prevSet[l] = true
	}
	currSet := make(map[string]bool)
	for _, l := range currLines {
		currSet[l] = true
	}

	var diff []string
	for _, l := range prevLines {
		if !currSet[l] {
			diff = append(diff, "- "+l)
		}
	}
	for _, l := range currLines {
		if !prevSet[l] {
			diff = append(diff, "+ "+l)
		}
	}

	output := strings.Join(diff, "\n")
	if output == "" {
		output = "No changes detected"
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: output,
		}},
	}, nil
}

// browserPDF saves the page as PDF.
func (h *Handlers) browserPDF(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	base64Data, err := api.PrintToPDF(s, ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to print PDF: %w", err)
	}

	// If filename provided, save to file
	if filename, ok := args["filename"].(string); ok && filename != "" {
		pdfData, err := base64.StdEncoding.DecodeString(base64Data)
		if err != nil {
			return nil, fmt.Errorf("failed to decode PDF: %w", err)
		}
		if err := os.WriteFile(filename, pdfData, 0644); err != nil {
			return nil, fmt.Errorf("failed to save PDF: %w", err)
		}
		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: fmt.Sprintf("PDF saved to %s (%d bytes)", filename, len(pdfData)),
			}},
		}, nil
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: base64Data,
		}},
	}, nil
}

// browserHighlight highlights an element with a visual overlay.
func (h *Handlers) browserHighlight(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	script := `(selector) => {
		const el = document.querySelector(selector);
		if (!el) return 'not_found';
		const prev = el.style.cssText;
		el.style.outline = '3px solid red';
		el.style.outlineOffset = '2px';
		el.style.backgroundColor = 'rgba(255,0,0,0.1)';
		setTimeout(() => { el.style.cssText = prev; }, 3000);
		return 'highlighted';
	}`

	result, err := h.client.CallFunction("", script, []interface{}{selector})
	if err != nil {
		return nil, fmt.Errorf("failed to highlight: %w", err)
	}

	if fmt.Sprintf("%v", result) == "not_found" {
		return nil, fmt.Errorf("element not found: %s", selector)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Highlighted %s (3 seconds)", selector),
		}},
	}, nil
}

// browserDblClick double-clicks an element.
func (h *Handlers) browserDblClick(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.DblClick(s, ctx, api.ElementParams{Selector: selector}); err != nil {
		return nil, fmt.Errorf("failed to double-click: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Double-clicked element: %s", selector),
		}},
	}, nil
}

// browserFocus focuses an element.
func (h *Handlers) browserFocus(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.FocusElement(s, ctx, api.ElementParams{Selector: selector}); err != nil {
		return nil, fmt.Errorf("failed to focus: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Focused element: %s", selector),
		}},
	}, nil
}

// browserCount counts matching elements.
func (h *Handlers) browserCount(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	count, err := api.GetCount(s, ctx, selector)
	if err != nil {
		return nil, fmt.Errorf("failed to count: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("%d", count),
		}},
	}, nil
}

// browserIsEnabled checks if an element is enabled.
func (h *Handlers) browserIsEnabled(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	enabled, err := api.IsEnabled(s, ctx, api.ElementParams{Selector: selector})
	if err != nil {
		return nil, fmt.Errorf("failed to check enabled: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("%v", enabled),
		}},
	}, nil
}

// browserIsChecked checks if an element is checked.
func (h *Handlers) browserIsChecked(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	checked, err := api.IsChecked(s, ctx, api.ElementParams{Selector: selector})
	if err != nil {
		return nil, fmt.Errorf("failed to check checked state: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("%v", checked),
		}},
	}, nil
}

// browserWaitForText waits until text appears on the page.
func (h *Handlers) browserWaitForText(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	text, ok := args["text"].(string)
	if !ok || text == "" {
		return nil, fmt.Errorf("text is required")
	}

	timeout := api.DefaultTimeout
	if t, ok := args["timeout"].(float64); ok {
		timeout = time.Duration(t) * time.Millisecond
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.WaitForText(s, ctx, text, timeout); err != nil {
		return nil, err
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Text %q found on page", text),
		}},
	}, nil
}

// browserWaitForFn waits until a JS expression returns truthy.
func (h *Handlers) browserWaitForFn(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	expression, ok := args["expression"].(string)
	if !ok || expression == "" {
		return nil, fmt.Errorf("expression is required")
	}

	timeout := api.DefaultTimeout
	if t, ok := args["timeout"].(float64); ok {
		timeout = time.Duration(t) * time.Millisecond
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	result, err := api.WaitForFunction(s, ctx, expression, timeout)
	if err != nil {
		return nil, err
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Expression returned truthy: %s", result),
		}},
	}, nil
}

// browserDialogAccept accepts a dialog (alert, confirm, prompt).
func (h *Handlers) browserDialogAccept(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	text, _ := args["text"].(string)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.DialogAccept(s, ctx, text); err != nil {
		return nil, fmt.Errorf("failed to accept dialog: %w", err)
	}

	msg := "Dialog accepted"
	if text != "" {
		msg = fmt.Sprintf("Dialog accepted with text: %q", text)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: msg,
		}},
	}, nil
}

// browserDialogDismiss dismisses a dialog.
func (h *Handlers) browserDialogDismiss(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.DialogDismiss(s, ctx); err != nil {
		return nil, fmt.Errorf("failed to dismiss dialog: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: "Dialog dismissed",
		}},
	}, nil
}

func (h *Handlers) browserDialogPending(args map[string]interface{}) (*ToolsCallResult, error) {
	clear, _ := args["clear"].(bool)
	data, _ := json.MarshalIndent(h.dialogBuffer, "", "  ")
	if clear {
		h.dialogBuffer = nil
	}
	return textResult(string(data)), nil
}

func (h *Handlers) browserActivity(args map[string]interface{}) (*ToolsCallResult, error) {
	limit := 50
	if raw, ok := args["limit"].(float64); ok && raw > 0 {
		limit = int(raw)
	}
	entries := h.activityBuffer
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	data, _ := json.MarshalIndent(entries, "", "  ")
	return textResult(string(data)), nil
}

// browserGetCookies returns all cookies.
func (h *Handlers) browserGetCookies(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	cookies, err := api.GetCookies(s, ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get cookies: %w", err)
	}

	if len(cookies) == 0 {
		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: "No cookies",
			}},
		}, nil
	}

	var lines []string
	for _, c := range cookies {
		lines = append(lines, fmt.Sprintf("%s=%s (domain=%s, path=%s)", c.Name, c.Value, c.Domain, c.Path))
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: strings.Join(lines, "\n"),
		}},
	}, nil
}

// browserSetCookie sets a cookie.
func (h *Handlers) browserSetCookie(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	name, ok := args["name"].(string)
	if !ok || name == "" {
		return nil, fmt.Errorf("name is required")
	}

	value, ok := args["value"].(string)
	if !ok {
		return nil, fmt.Errorf("value is required")
	}

	domain, _ := args["domain"].(string)
	path, _ := args["path"].(string)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.SetCookie(s, ctx, name, value, domain, path); err != nil {
		return nil, fmt.Errorf("failed to set cookie: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Cookie set: %s=%s", name, value),
		}},
	}, nil
}

// browserDeleteCookies deletes cookies.
func (h *Handlers) browserDeleteCookies(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	name, _ := args["name"].(string)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.DeleteCookies(s, ctx, name); err != nil {
		return nil, fmt.Errorf("failed to delete cookies: %w", err)
	}

	msg := "All cookies deleted"
	if name != "" {
		msg = fmt.Sprintf("Cookie %q deleted", name)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: msg,
		}},
	}, nil
}

// browserMouseMove moves the mouse to coordinates.
func (h *Handlers) browserMouseMove(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	x, ok := args["x"].(float64)
	if !ok {
		return nil, fmt.Errorf("x is required")
	}
	y, ok := args["y"].(float64)
	if !ok {
		return nil, fmt.Errorf("y is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.MouseMove(s, ctx, int(x), int(y)); err != nil {
		return nil, fmt.Errorf("failed to move mouse: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Mouse moved to (%d, %d)", int(x), int(y)),
		}},
	}, nil
}

// browserMouseDown presses a mouse button.
func (h *Handlers) browserMouseDown(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	button := 0
	if b, ok := args["button"].(float64); ok {
		button = int(b)
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.MouseDown(s, ctx, button); err != nil {
		return nil, fmt.Errorf("failed to press mouse button: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Mouse button %d pressed", button),
		}},
	}, nil
}

// browserMouseUp releases a mouse button.
func (h *Handlers) browserMouseUp(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	button := 0
	if b, ok := args["button"].(float64); ok {
		button = int(b)
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.MouseUp(s, ctx, button); err != nil {
		return nil, fmt.Errorf("failed to release mouse button: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Mouse button %d released", button),
		}},
	}, nil
}

// browserMouseClick clicks at coordinates or at the current position.
func (h *Handlers) browserMouseClick(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	button := 0
	if b, ok := args["button"].(float64); ok {
		button = int(b)
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	x, hasX := args["x"].(float64)
	y, hasY := args["y"].(float64)
	if hasX && hasY {
		if err := api.MouseClick(s, ctx, int(x), int(y), button); err != nil {
			return nil, fmt.Errorf("failed to click: %w", err)
		}
	} else {
		// Click at current position (down+up only)
		if err := api.MouseDown(s, ctx, button); err != nil {
			return nil, fmt.Errorf("failed to click: %w", err)
		}
		if err := api.MouseUp(s, ctx, button); err != nil {
			return nil, fmt.Errorf("failed to click: %w", err)
		}
	}

	msg := "Clicked at current position"
	if hasX && hasY {
		msg = fmt.Sprintf("Clicked at (%d, %d)", int(x), int(y))
	}
	if button != 0 {
		msg += fmt.Sprintf(" with button %d", button)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: msg,
		}},
	}, nil
}

// browserDrag drags from one element to another.
func (h *Handlers) browserDrag(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	source, ok := args["source"].(string)
	if !ok || source == "" {
		return nil, fmt.Errorf("source selector is required")
	}
	source = h.resolveSelector(source)

	target, ok := args["target"].(string)
	if !ok || target == "" {
		return nil, fmt.Errorf("target selector is required")
	}
	target = h.resolveSelector(target)

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.DragTo(s, ctx, api.ElementParams{Selector: source}, api.ElementParams{Selector: target}); err != nil {
		return nil, fmt.Errorf("failed to drag: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Dragged %q to %q", source, target),
		}},
	}, nil
}

// browserSetViewport sets the viewport size.
func (h *Handlers) browserSetViewport(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	width, ok := args["width"].(float64)
	if !ok {
		return nil, fmt.Errorf("width is required")
	}
	height, ok := args["height"].(float64)
	if !ok {
		return nil, fmt.Errorf("height is required")
	}

	dpr := 0.0
	if d, ok := args["devicePixelRatio"].(float64); ok {
		dpr = d
	}
	metadata := deviceMetadata{
		UserAgent: stringArg(args, "userAgent"),
	}
	if v, ok := args["isMobile"].(bool); ok {
		metadata.IsMobile = v
	}
	if v, ok := args["hasTouch"].(bool); ok {
		metadata.HasTouch = v
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.SetViewport(s, ctx, int(width), int(height), dpr); err != nil {
		return nil, fmt.Errorf("failed to set viewport: %w", err)
	}
	if metadata.UserAgent != "" || metadata.IsMobile || metadata.HasTouch {
		if err := h.applyDeviceMetadata(s, ctx, metadata); err != nil {
			return nil, fmt.Errorf("failed to apply device metadata: %w", err)
		}
	}

	msg := fmt.Sprintf("Viewport set to %dx%d", int(width), int(height))
	if dpr > 0 {
		msg += fmt.Sprintf(" (DPR: %.1f)", dpr)
	}
	if metadata.UserAgent != "" || metadata.IsMobile || metadata.HasTouch {
		msg += " with device metadata"
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: msg,
		}},
	}, nil
}

func (h *Handlers) applyDeviceMetadata(s api.Session, ctx string, metadata deviceMetadata) error {
	script := deviceMetadataScript(metadata)
	_, _ = h.browserAddInitScript(map[string]interface{}{"script": script, "userContext": "default"})
	_, err := api.CallScript(s, ctx, "() => { "+script+"; return true; }", []map[string]interface{}{})
	return err
}

func deviceMetadataScript(metadata deviceMetadata) string {
	data, _ := json.Marshal(metadata)
	return fmt.Sprintf(`
const vibiumDevice = %s;
const defineNavigator = (name, value) => {
  try {
    Object.defineProperty(Navigator.prototype, name, { configurable: true, get: () => value });
  } catch (_) {
    try { Object.defineProperty(navigator, name, { configurable: true, get: () => value }); } catch (_) {}
  }
};
if (vibiumDevice.UserAgent) defineNavigator("userAgent", vibiumDevice.UserAgent);
defineNavigator("maxTouchPoints", vibiumDevice.HasTouch ? 5 : 0);
defineNavigator("msMaxTouchPoints", vibiumDevice.HasTouch ? 5 : 0);
try {
  window.__VIBIUM_DEVICE__ = {
    userAgent: vibiumDevice.UserAgent || navigator.userAgent,
    isMobile: !!vibiumDevice.IsMobile,
    hasTouch: !!vibiumDevice.HasTouch
  };
} catch (_) {}
`, string(data))
}

// browserGetViewport returns the current viewport dimensions.
func (h *Handlers) browserGetViewport(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	result, err := api.EvalSimpleScript(s, ctx, "() => JSON.stringify({width: window.innerWidth, height: window.innerHeight, devicePixelRatio: window.devicePixelRatio})")
	if err != nil {
		return nil, fmt.Errorf("failed to get viewport: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: result,
		}},
	}, nil
}

// browserGetWindow returns the OS browser window state and dimensions.
func (h *Handlers) browserGetWindow(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	win, err := api.GetWindow(s)
	if err != nil {
		return nil, err
	}

	jsonBytes, _ := json.Marshal(win)
	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: string(jsonBytes),
		}},
	}, nil
}

// browserSetWindow sets the OS browser window size, position, or state.
func (h *Handlers) browserSetWindow(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	if h.launchResult == nil {
		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: "Not supported for remote browsers",
			}},
			IsError: true,
		}, nil
	}

	state, _ := args["state"].(string)
	width, hasWidth := args["width"].(float64)
	height, hasHeight := args["height"].(float64)
	x, hasX := args["x"].(float64)
	y, hasY := args["y"].(float64)

	opts := api.SetWindowOpts{State: state}
	if hasWidth {
		w := int(width)
		opts.Width = &w
	}
	if hasHeight {
		h := int(height)
		opts.Height = &h
	}
	if hasX {
		xv := int(x)
		opts.X = &xv
	}
	if hasY {
		yv := int(y)
		opts.Y = &yv
	}

	if err := api.SetWindow(h.launchResult.Port, h.launchResult.SessionID, opts); err != nil {
		return nil, err
	}

	msg := "Window updated"
	if state != "" && state != "normal" {
		msg = fmt.Sprintf("Window state set to %s", state)
	} else if hasWidth && hasHeight {
		msg = fmt.Sprintf("Window set to %dx%d", int(width), int(height))
		if hasX && hasY {
			msg += fmt.Sprintf(" at (%d, %d)", int(x), int(y))
		}
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: msg,
		}},
	}, nil
}

// browserEmulateMedia overrides CSS media features.
func (h *Handlers) browserEmulateMedia(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	overrides := map[string]interface{}{}
	for _, key := range []string{"media", "colorScheme", "reducedMotion", "forcedColors", "contrast"} {
		if v, ok := args[key].(string); ok && v != "" {
			overrides[key] = v
		}
	}
	if len(overrides) == 0 {
		return nil, fmt.Errorf("at least one media feature override is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	if err := api.EmulateMedia(s, ctx, overrides); err != nil {
		return nil, fmt.Errorf("failed to emulate media: %w", err)
	}

	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Media emulation applied: %v", keys),
		}},
	}, nil
}

// browserSetGeolocation overrides the browser geolocation.
func (h *Handlers) browserSetGeolocation(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	latitude, ok := args["latitude"].(float64)
	if !ok {
		return nil, fmt.Errorf("latitude is required")
	}
	longitude, ok := args["longitude"].(float64)
	if !ok {
		return nil, fmt.Errorf("longitude is required")
	}

	accuracy := 1.0
	if a, ok := args["accuracy"].(float64); ok {
		accuracy = a
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	if err := api.SetGeolocation(s, ctx, latitude, longitude, accuracy); err != nil {
		return nil, fmt.Errorf("failed to set geolocation: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Geolocation set to (%f, %f)", latitude, longitude),
		}},
	}, nil
}

// browserSetContent replaces the page HTML content.
func (h *Handlers) browserSetContent(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	html, ok := args["html"].(string)
	if !ok || html == "" {
		return nil, fmt.Errorf("html is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.SetContent(s, ctx, html); err != nil {
		return nil, fmt.Errorf("failed to set content: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Page content set (%d chars)", len(html)),
		}},
	}, nil
}

// browserFrames lists all child frames (iframes) on the page.
func (h *Handlers) browserFrames(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	frames, err := api.ListFrames(s, ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get frames: %w", err)
	}

	if len(frames) == 0 {
		return &ToolsCallResult{
			Content: []Content{{
				Type: "text",
				Text: "No frames found",
			}},
		}, nil
	}

	framesJSON, _ := json.Marshal(frames)
	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: string(framesJSON),
		}},
	}, nil
}

// browserFrame finds a frame by name or URL substring.
func (h *Handlers) browserFrame(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	nameOrURL, ok := args["nameOrUrl"].(string)
	if !ok || nameOrURL == "" {
		return nil, fmt.Errorf("nameOrUrl is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}

	frame, err := api.FindFrame(s, ctx, nameOrURL)
	if err != nil {
		return nil, fmt.Errorf("failed to find frame: %w", err)
	}
	if frame == nil {
		return nil, fmt.Errorf("no frame matching %q", nameOrURL)
	}

	result, _ := json.Marshal(frame)
	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: string(result),
		}},
	}, nil
}

// browserUpload sets files on an input[type=file] element.
func (h *Handlers) browserUpload(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	selector, ok := args["selector"].(string)
	if !ok || selector == "" {
		return nil, fmt.Errorf("selector is required")
	}
	selector = h.resolveSelector(selector)

	filesRaw, ok := args["files"]
	if !ok {
		return nil, fmt.Errorf("files is required")
	}

	var files []string
	switch v := filesRaw.(type) {
	case []interface{}:
		for _, f := range v {
			if s, ok := f.(string); ok {
				files = append(files, s)
			}
		}
	default:
		return nil, fmt.Errorf("files must be an array of strings")
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("at least one file path is required")
	}

	s := h.newSession()
	ctx, err := s.GetContextID()
	if err != nil {
		return nil, err
	}
	if err := api.Upload(s, ctx, api.ElementParams{Selector: selector}, files); err != nil {
		return nil, fmt.Errorf("failed to set files: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Set %d file(s) on %s", len(files), selector),
		}},
	}, nil
}

// browserRecordStart starts recording.
func (h *Handlers) browserRecordStart(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	if h.recorder != nil {
		return nil, fmt.Errorf("already recording — stop it first")
	}

	opts := api.ParseRecordingOptions(args)
	if opts.Name == "" {
		opts.Name = "record"
	}
	name := opts.Name

	h.recorder = api.NewRecorder()
	h.recorder.Start(opts)

	// Subscribe to events and feed them to the recorder
	h.client.SendCommand("session.subscribe", map[string]interface{}{
		"events": []string{
			"network.beforeRequestSent",
			"network.responseCompleted",
			"network.fetchError",
			"log.entryAdded",
			"browsingContext.userPromptOpened",
			"browsingContext.downloadWillBegin",
			"browsingContext.load",
			"browsingContext.fragmentNavigated",
		},
	})
	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Recording %q started (screenshots: %v, snapshots: %v)", name, opts.Screenshots, opts.Snapshots),
		}},
	}, nil
}

// browserRecordStop stops recording and saves to a ZIP file.
func (h *Handlers) browserRecordStop(args map[string]interface{}) (*ToolsCallResult, error) {
	if h.recorder == nil {
		return nil, fmt.Errorf("no recording in progress")
	}

	// Stop screenshot goroutine before stopping the recorder
	h.recorder.StopScreenshots()

	path, _ := args["path"].(string)
	if path == "" {
		path = "record.zip"
	}

	zipData, err := h.recorder.Stop()
	if err != nil {
		h.recorder = nil
		return nil, fmt.Errorf("failed to stop recording: %w", err)
	}

	if err := api.WriteRecordToFile(zipData, path); err != nil {
		h.recorder = nil
		return nil, fmt.Errorf("failed to write recording: %w", err)
	}

	h.recorder = nil

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Recording saved to %s", path),
		}},
	}, nil
}

// browserRecordStartGroup starts a named group in the recording.
func (h *Handlers) browserRecordStartGroup(args map[string]interface{}) (*ToolsCallResult, error) {
	if h.recorder == nil {
		return nil, fmt.Errorf("no recording in progress")
	}

	name, _ := args["name"].(string)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}

	h.recorder.StartGroup(name)

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Started group %q", name),
		}},
	}, nil
}

// browserRecordStopGroup ends the current group in the recording.
func (h *Handlers) browserRecordStopGroup(args map[string]interface{}) (*ToolsCallResult, error) {
	if h.recorder == nil {
		return nil, fmt.Errorf("no recording in progress")
	}

	h.recorder.StopGroup()

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: "Stopped group",
		}},
	}, nil
}

// browserRecordStartChunk starts a new chunk within the current recording.
func (h *Handlers) browserRecordStartChunk(args map[string]interface{}) (*ToolsCallResult, error) {
	if h.recorder == nil {
		return nil, fmt.Errorf("no recording in progress")
	}

	name, _ := args["name"].(string)
	title, _ := args["title"].(string)

	h.recorder.StartChunk(name, title)

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: "Started new recording chunk",
		}},
	}, nil
}

// browserRecordStopChunk packages the current chunk into a zip file.
// Recording remains active for additional chunks.
func (h *Handlers) browserRecordStopChunk(args map[string]interface{}) (*ToolsCallResult, error) {
	if h.recorder == nil {
		return nil, fmt.Errorf("no recording in progress")
	}

	path, _ := args["path"].(string)
	if path == "" {
		path = "chunk.zip"
	}

	zipData, err := h.recorder.StopChunk()
	if err != nil {
		return nil, fmt.Errorf("failed to stop chunk: %w", err)
	}

	if err := api.WriteRecordToFile(zipData, path); err != nil {
		return nil, fmt.Errorf("failed to write chunk: %w", err)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Chunk saved to %s", path),
		}},
	}, nil
}

// browserStorageState exports cookies, localStorage, and sessionStorage.
func (h *Handlers) browserStorageState(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	// Get cookies
	cookies, err := h.client.GetCookies("")
	if err != nil {
		return nil, fmt.Errorf("failed to get cookies: %w", err)
	}

	// Get localStorage and sessionStorage
	script := `JSON.stringify({
		origin: location.origin,
		localStorage: (function() {
			var ls = {};
			for (var i = 0; i < localStorage.length; i++) {
				var key = localStorage.key(i);
				ls[key] = localStorage.getItem(key);
			}
			return ls;
		})(),
		sessionStorage: (function() {
			var ss = {};
			for (var i = 0; i < sessionStorage.length; i++) {
				var key = sessionStorage.key(i);
				ss[key] = sessionStorage.getItem(key);
			}
			return ss;
		})()
	})`

	storageResult, err := h.client.Evaluate("", script)
	if err != nil {
		return nil, fmt.Errorf("failed to get storage: %w", err)
	}

	// Build combined state
	state := map[string]interface{}{
		"cookies": cookies,
		"storage": storageResult,
	}

	stateJSON, _ := json.MarshalIndent(state, "", "  ")
	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: string(stateJSON),
		}},
	}, nil
}

// browserRestoreStorage restores cookies and storage from a JSON state.
func (h *Handlers) browserRestoreStorage(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	path, ok := args["path"].(string)
	if !ok || path == "" {
		return nil, fmt.Errorf("path is required")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read state file: %w", err)
	}

	var state struct {
		Cookies []bidi.Cookie   `json:"cookies"`
		Storage json.RawMessage `json:"storage"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("failed to parse state file: %w", err)
	}

	// Restore cookies
	for _, cookie := range state.Cookies {
		if err := h.client.SetCookie("", cookie); err != nil {
			log.Debug("failed to restore cookie", "name", cookie.Name, "error", err)
		}
	}

	// Restore localStorage/sessionStorage if present
	if len(state.Storage) > 0 {
		script := fmt.Sprintf(`(function() {
			var state = %s;
			if (state.localStorage) {
				for (var key in state.localStorage) {
					localStorage.setItem(key, state.localStorage[key]);
				}
			}
			if (state.sessionStorage) {
				for (var key in state.sessionStorage) {
					sessionStorage.setItem(key, state.sessionStorage[key]);
				}
			}
			return 'ok';
		})()`, string(state.Storage))
		h.client.Evaluate("", script)
	}

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Storage state restored from %s (%d cookies)", path, len(state.Cookies)),
		}},
	}, nil
}

// browserDownloadSetDir sets the download directory.
func (h *Handlers) browserDownloadSetDir(args map[string]interface{}) (*ToolsCallResult, error) {
	if err := h.ensureBrowser(); err != nil {
		return nil, err
	}

	dir, ok := args["path"].(string)
	if !ok || dir == "" {
		return nil, fmt.Errorf("path is required")
	}

	// Create directory if it doesn't exist
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create download directory: %w", err)
	}

	// Make absolute
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve path: %w", err)
	}

	// Get the connection to set download behavior
	params := map[string]interface{}{
		"downloadBehavior": map[string]interface{}{
			"type":              "allowed",
			"destinationFolder": absDir,
		},
	}

	if _, err := h.client.SendCommand("browser.setDownloadBehavior", params); err != nil {
		return nil, fmt.Errorf("failed to set download directory: %w", err)
	}

	h.downloadDir = absDir

	return &ToolsCallResult{
		Content: []Content{{
			Type: "text",
			Text: fmt.Sprintf("Download directory set to %s", absDir),
		}},
	}, nil
}
