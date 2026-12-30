package settings

import (
	"context"
	"html/template"
	"net/http"
	"slices"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// PrefLanguage is the preference that holds a principal's language: a tag of
// ui.Offered, or "" for the browser's. ui/msg cannot declare it, because
// ui/prefs depends on ui/msg through ui/shell.
const PrefLanguage = "ui.language"

// The language card's route.
const (
	LanguageRouteName = "ui.language"
	LanguageRoutePath = "/ui/language"
)

// Language is the typed handle of the language preference.
type Language struct {
	Pref prefs.Pref[string]
}

// DefineLanguage declares the preference on s, for a store its caller owns.
func DefineLanguage(s *prefs.Store) (Language, error) {
	p, err := prefs.Define(s, PrefLanguage, "")
	return Language{Pref: p}, err
}

type languageForm struct {
	Language string `json:"language"`
}

type languageOption struct {
	Tag, Name string
	Chosen    bool
}

type languageCard struct {
	Action, Token string
	Languages     []languageOption
}

var languageViews = template.Must(ui.Template("settings.language").Parse(
	`{{define "settings.language"}}<section class="settings-card" id="general-language" aria-labelledby="general-language-title">` +
		`<h2 id="general-language-title">{{t "settings.general.language"}}</h2>` +
		`<form id="general-language-form" method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<select id="general-language-choice" name="language" aria-labelledby="general-language-title"><option value="">{{t "settings.general.language.browser"}}</option>` +
		`{{range .Languages}}<option value="{{.Tag}}" lang="{{.Tag}}"{{if .Chosen}} selected{{end}}>{{.Name}}</option>{{end}}</select>` +
		`<button type="submit" id="general-language-apply" class="k-button" data-variant="primary" data-size="sm">{{t "theme.apply"}}</button></form></section>{{end}}`))

var languageView = ui.Register[languageCard]("settings.language", languageViews)

// Section draws the General section's language card for rq's principal: the
// browser's language, which a stored tag that is no longer offered reads as,
// then every offered one by its own name.
func (l Language) Section(ctx context.Context, rq ui.Req) (ui.SafeHTML, error) {
	stored := l.Pref.Get(ctx, access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID})
	c := languageCard{Action: LanguageRoutePath, Token: rq.FormToken}
	for _, tag := range ui.Offered() {
		name := tag
		if i := slices.IndexFunc(msg.Builtin, func(b msg.Language) bool { return b.Tag == tag }); i >= 0 {
			name = msg.Builtin[i].Name
		}
		c.Languages = append(c.Languages, languageOption{Tag: tag, Name: name, Chosen: tag == stored})
	}
	return languageView.HTML(rq, c)
}

// Route stores the owner's choice and goes back to the page it came from, which
// loads in the new language. It refuses a tag that is not offered.
func (l Language) Route() web.Route {
	return web.Route{Name: LanguageRouteName, Method: http.MethodPost, Pattern: LanguageRoutePath, Kind: web.Action,
		Access: access.Owner(), Form: &languageForm{}, Handle: func(rq *web.Request) web.Response {
			f, bad := web.FormAs[*languageForm](rq)
			if bad != nil {
				return bad
			}
			if f.Language != "" && !slices.Contains(ui.Offered(), f.Language) {
				return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Key: ui.MsgKey(msg.SettingsLanguageRefused)}
			}
			if err := l.Pref.Set(rq.Context(), rq.Principal(), f.Language); err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.Go(theme.Back(rq.Header("Referer")))
		}}
}

// languageComponent runs beneath ui.settings while ui.prefs is mounted: it
// declares the preference, has host.web resolve each admitted request by it,
// registers the route and puts the card's handle in card.
func languageComponent(card *atomic.Pointer[Language]) *cordis.Component {
	return cordis.Define(Name+".language", func(ctx *cordis.Context, _ cordis.None) error {
		routes, err := web.Key.Get(ctx)
		if err != nil {
			return err
		}
		p, err := prefs.Declare(ctx, PrefLanguage, "")
		if err != nil {
			return err
		}
		l := Language{Pref: p}
		if _, err := routes.Handle(ctx, l.Route()); err != nil {
			return err
		}
		_, err = ctx.Effect("stored language", func() (cordis.Disposer, error) {
			card.Store(&l)
			routes.SetLanguage(p.Get)
			return func() error {
				routes.SetLanguage(nil)
				card.Store(nil)
				return nil
			}, nil
		})
		return err
	}, cordis.WithInject(web.Key.Name(), prefs.Key.Name()))
}
