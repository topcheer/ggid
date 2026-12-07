package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Hosted login page tab bar on narrow viewports (iPhone portrait, 402pt):
// the labels used to wrap onto two lines ("密码登/录", "邮箱验证/码") because
// the flex items were allowed to shrink below their text width. Pin the fix:
// labels never wrap, tabs never shrink, the bar scrolls horizontally instead,
// and the bar stays one row with all four methods enabled.
func TestLoginPage_TabsNeverWrap(t *testing.T) {
	rec := httptest.NewRecorder()
	renderDynamicLoginPage(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?client_id=c", nil),
		uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		[]string{"password", "passkey", "sms_otp", "email_otp"}, "https://auth.example.com", false)
	page := rec.Body.String()

	for _, want := range []string{
		// tab labels can never wrap
		".tab{flex:0 0 auto;",
		"white-space:nowrap",
		// the bar is a horizontal scroll container with the track at least as
		// wide as the card, so a too-narrow bar scrolls instead of squeezing
		".tabs-wrap{overflow-x:auto;",
		".tabs{display:flex;gap:4px;width:max-content;min-width:100%;border-bottom:2px solid #eee}",
		// the card (a flex item of body) may shrink below its content's min width
		".card{background:#fff;border-radius:12px;padding:40px;width:400px;max-width:90vw;min-width:0;",
		// narrow screens shrink padding instead of breaking lines
		"@media (max-width:480px){.card{padding:28px 18px}.tab{padding:10px 6px}}",
		// markup: one tab row inside the scroll wrapper, all four methods present
		`<div class="tabs-wrap"><div class="tabs">`,
		`<div class="tab active" data-idx="0">密码登录</div>`,
		`<div class="tab" data-idx="1">Passkey</div>`,
		`<div class="tab" data-idx="2">短信验证码</div>`,
		`<div class="tab" data-idx="3">邮箱验证码</div>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("login page is missing %q", want)
		}
	}
	// The old wrapping-prone rules must be gone.
	if strings.Contains(page, ".tab{padding:10px 16px;font-size:14px;") {
		t.Error("login page still carries the wrapping-prone .tab rule (no nowrap, shrinkable)")
	}
	if strings.Count(page, `class="tabs-wrap"`) != 1 || strings.Count(page, `class="tabs"`) != 1 {
		t.Error("exactly one tab row inside one scroll wrapper")
	}
	// Default tab selection logic is untouched: the first enabled tab is active.
	if strings.Count(page, `class="tab active"`) != 1 || !strings.Contains(page, `class="tab active" data-idx="0"`) {
		t.Error("exactly the first tab must be active by default")
	}
	// fmt verbs: the page is rendered through fmt.Fprintf, so an unescaped '%'
	// in the CSS would surface as a "%!verb(MISSING)" artefact (go vet flags
	// it too) - and the rendered sheet must carry the real percentage.
	if strings.Contains(page, "%!") {
		t.Error("login page contains a fmt artefact (%!...): unescaped '%' in the template")
	}
	if !strings.Contains(page, "min-width:100%;") {
		t.Error("rendered CSS must carry min-width:100% (escaped as %% in the template)")
	}
}
