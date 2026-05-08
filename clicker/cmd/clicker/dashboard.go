package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/spf13/cobra"
	"github.com/vibium/clicker/internal/agent"
)

func newDashboardCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "dashboard",
		Short: "Run a local browser observability dashboard",
	}

	startCmd := &cobra.Command{
		Use:   "start",
		Short: "Start the dashboard web server",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			port, _ := cmd.Flags().GetInt("port")
			mux := http.NewServeMux()
			mux.HandleFunc("/", dashboardIndex)
			mux.HandleFunc("/api/state", dashboardState)
			mux.HandleFunc("/api/screenshot", dashboardScreenshot)
			mux.HandleFunc("/api/chat", dashboardChat)
			addr := ":" + strconv.Itoa(port)
			fmt.Printf("Dashboard listening on http://127.0.0.1:%d\n", port)
			if err := http.ListenAndServe(addr, mux); err != nil {
				printError(err)
			}
		},
	}
	startCmd.Flags().Int("port", 4848, "Dashboard port")
	cmd.AddCommand(startCmd)
	return cmd
}

func dashboardIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Vibium Dashboard</title>
<style>
body{margin:0;font:14px system-ui,sans-serif;background:#101317;color:#f3f5f7}
header{height:48px;display:flex;align-items:center;gap:16px;padding:0 16px;border-bottom:1px solid #2a3038}
main{display:grid;grid-template-columns:minmax(0,1fr) 420px;height:calc(100vh - 49px)}
#shot{width:100%;height:100%;object-fit:contain;background:#050607}
aside{border-left:1px solid #2a3038;padding:14px;overflow:auto}
h2{font-size:13px;margin:18px 0 8px;color:#aab3bd;text-transform:uppercase}
pre{white-space:pre-wrap;background:#171c22;border:1px solid #2a3038;border-radius:6px;padding:10px;max-height:220px;overflow:auto}
input,button{font:inherit}
.chat{display:flex;gap:8px}.chat input{min-width:0;flex:1;background:#171c22;color:#f3f5f7;border:1px solid #2a3038;border-radius:5px;padding:8px}.chat button{background:#d8e4ff;color:#101317;border:0;border-radius:5px;padding:8px 10px}
.muted{color:#aab3bd}
.sessions{display:grid;gap:8px}
.session{border:1px solid #2a3038;border-radius:6px;background:#171c22;padding:10px}
.session.active{border-color:#d8e4ff}
.session .top{display:flex;justify-content:space-between;gap:8px;margin-bottom:6px}
.session .label{font-weight:650}
.session .url{color:#aab3bd;word-break:break-all}
.pill{background:#2a3038;border-radius:999px;padding:2px 7px;font-size:12px;color:#d8e4ff}
</style>
</head>
<body>
<header><strong>Vibium Dashboard</strong><span id="title" class="muted"></span></header>
<main><img id="shot" alt=""><aside><h2>URL</h2><pre id="url"></pre><h2>Sessions</h2><div id="sessions" class="sessions"></div><h2>Activity</h2><pre id="activity"></pre><h2>Console</h2><pre id="console"></pre><h2>Chat</h2><div class="chat"><input id="chatInput" placeholder="Instruction"><button onclick="chat()">Plan</button></div><pre id="chatOut"></pre></aside></main>
<script>
function escapeHtml(s){return String(s||'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));}
function renderSessions(sessions){
  if(!Array.isArray(sessions)||!sessions.length){document.getElementById('sessions').textContent='No pages open';return;}
  document.getElementById('sessions').innerHTML=sessions.map(p=>{
    const name=p.label||('Page '+p.index);
    const context=(p.context||'').slice(0,8);
    const userContext=p.userContext?'<span class="pill">'+escapeHtml(p.userContext)+'</span>':'';
    return '<div class="session '+(p.active?'active':'')+'"><div class="top"><span class="label">'+escapeHtml(name)+'</span><span class="pill">'+escapeHtml(context)+'</span></div><div class="url">'+escapeHtml(p.url||'about:blank')+'</div><div>'+userContext+(p.active?' <span class="pill">active</span>':'')+'</div></div>';
  }).join('');
}
async function refresh(){
  document.getElementById('shot').src='/api/screenshot?ts='+Date.now();
  const state=await fetch('/api/state').then(r=>r.json()).catch(e=>({error:String(e)}));
  document.getElementById('title').textContent=state.title||'';
  document.getElementById('url').textContent=state.url||state.error||'';
  renderSessions(state.sessions);
  document.getElementById('activity').textContent=state.activity||'';
  document.getElementById('console').textContent=state.console||'';
}
async function chat(){
  const instruction=document.getElementById('chatInput').value;
  const response=await fetch('/api/chat',{method:'POST',body:instruction}).then(r=>r.text()).catch(e=>String(e));
  document.getElementById('chatOut').textContent=response;
}
refresh(); setInterval(refresh, 1500);
</script>
</body>
</html>`)
}

func dashboardState(w http.ResponseWriter, r *http.Request) {
	state := map[string]interface{}{}
	if result, err := daemonCall("browser_get_title", map[string]interface{}{}); err == nil {
		state["title"] = extractText(result)
	} else {
		state["error"] = err.Error()
	}
	if result, err := daemonCall("browser_get_url", map[string]interface{}{}); err == nil {
		state["url"] = extractText(result)
	}
	if result, err := daemonCall("browser_pages_detail", map[string]interface{}{}); err == nil {
		var sessions []map[string]interface{}
		if json.Unmarshal([]byte(extractText(result)), &sessions) == nil {
			state["sessions"] = sessions
		}
	}
	if result, err := daemonCall("browser_activity", map[string]interface{}{"limit": 25}); err == nil {
		state["activity"] = extractText(result)
	}
	if result, err := daemonCall("browser_console", map[string]interface{}{}); err == nil {
		state["console"] = extractText(result)
	}
	w.Header().Set("Content-Type", "application/json")
	printDashboardJSON(w, state)
}

func dashboardChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	prompt := buildChatPrompt(string(body))
	commands, err := chatCommands(prompt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	printDashboardJSON(w, commands)
}

func dashboardScreenshot(w http.ResponseWriter, r *http.Request) {
	result, err := daemonCall("browser_screenshot", map[string]interface{}{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	data := extractImageData(result)
	if data == "" {
		http.Error(w, "screenshot unavailable", http.StatusBadGateway)
		return
	}
	png, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(png)
}

func extractImageData(result interface{}) string {
	callResult, ok := result.(*agent.ToolsCallResult)
	if !ok || callResult == nil {
		return ""
	}
	for _, content := range callResult.Content {
		if content.Type == "image" && content.Data != "" {
			return content.Data
		}
	}
	return ""
}

func printDashboardJSON(w http.ResponseWriter, value interface{}) {
	if err := json.NewEncoder(w).Encode(value); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
