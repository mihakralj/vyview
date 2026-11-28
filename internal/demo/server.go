package demo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

//go:embed templates/*.html assets/*
var files embed.FS

func Handler() (http.Handler, error) {
	return HandlerWithProvider(Fixtures{})
}

func HandlerWithProvider(provider Provider) (http.Handler, error) {
	tmpl, err := template.ParseFS(files, "templates/*.html")
	if err != nil {
		return nil, err
	}
	if err := parseProTemplates(tmpl); err != nil {
		return nil, err
	}
	assets, err := fs.Sub(files, "assets")
	if err != nil {
		return nil, err
	}
	var themeScript bytes.Buffer
	if err := tmpl.ExecuteTemplate(&themeScript, "theme-script", nil); err != nil {
		return nil, err
	}
	hash := sha256.Sum256(themeScript.Bytes())
	csp := "default-src 'none'; script-src 'self' 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) +
		"'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

	renderBytes := func(name string, data any) ([]byte, error) {
		var body bytes.Buffer
		if err := tmpl.ExecuteTemplate(&body, name, data); err != nil {
			return nil, err
		}
		return body.Bytes(), nil
	}
	render := func(w http.ResponseWriter, name string, data any) {
		body, err := renderBytes(name, data)
		if err != nil {
			log.Printf("render %s: %v", name, err)
			http.Error(w, "Unable to render view", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
	}
	providerError := func(w http.ResponseWriter, r *http.Request, err error) {
		if errors.Is(err, ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		log.Printf("read snapshot for %s: %v", r.URL.Path, err)
		http.Error(w, "Unable to read snapshot", http.StatusServiceUnavailable)
	}

	buildView := func(ctx context.Context, reqPath string, q url.Values) (tmplName string, viewData any, badReq string, err error) {
		var meta ShellMeta
		if mp, ok := provider.(MetaProvider); ok {
			meta = mp.Meta(ctx)
		}
		rangeID := q.Get("range")
		if rangeID == "" {
			if meta.Live {
				rangeID = "live"
			} else {
				rangeID = "24h"
			}
		}
		if rangeID != "live" && rangeID != "1h" && rangeID != "6h" && rangeID != "24h" && rangeID != "7d" {
			return "", nil, "unknown range", nil
		}
		if !meta.Live && rangeID == "live" {
			return "", nil, "unknown range", nil
		}
		scenario := q.Get("scenario")
		if scenario == "" {
			scenario = "warning"
		}
		if scenario != "normal" && scenario != "warning" && scenario != "unavailable" {
			return "", nil, "unknown demo scenario", nil
		}
		theme := q.Get("scoutTheme")
		if theme != "" && theme != "dark" && theme != "light" && theme != "system" {
			return "", nil, "unknown theme", nil
		}
		if reqPath == "/" {
			data, err := provider.Overview(ctx, rangeID, scenario)
			if err != nil {
				return "", nil, "", err
			}
			if data.WANName == "" {
				data.WANName = "eth0"
			}
			if data.ChartUnit == "" {
				data.ChartUnit = "Mb/s"
			}
			if data.AxisLabels[0] == "" {
				data.AxisLabels = [5]string{"1,000", "750", "500", "250", "0"}
			}
			view := OverviewView{Overview: data, Shell: shellWithMeta("/", "Overview", scenario, rangeID, theme, meta), EvidenceLinks: make(map[string]string)}
			view.Ranges = append([]RangeOption(nil), data.Ranges...)
			for i := range data.Ranges {
				view.Ranges[i].Href = viewURLMode(meta.Live, "/", scenario, data.Ranges[i].ID, "scoutTheme", theme)
			}
			for _, target := range []string{"/interfaces", "/health", "/system", "/clients", "/logs", "/interfaces/eth0"} {
				view.EvidenceLinks[target] = viewURLMode(meta.Live, target, scenario, rangeID, "scoutTheme", theme)
			}
			wanHref := "/interfaces"
			if data.WANName != "" && data.WANName != "—" {
				wanHref = "/interfaces/" + url.PathEscape(data.WANName)
			}
			view.EvidenceLinks["wan"] = viewURLMode(meta.Live, wanHref, scenario, rangeID, "scoutTheme", theme)
			for _, link := range data.Links {
				view.EvidenceLinks[link.Name] = viewURLMode(meta.Live, "/interfaces/"+url.PathEscape(link.Name), scenario, rangeID, "scoutTheme", theme)
			}
			return "overview.html", view, "", nil
		}
		if reqPath == "/search" {
			query := strings.TrimSpace(q.Get("q"))
			search := SearchView{Shell: shellWithMeta("/search", "Search & page index", scenario, rangeID, theme, meta), Query: query}
			for _, destination := range destinations {
				if matches(query, destination.Title, destination.Path) {
					search.Results = append(search.Results, SearchHit{destination.Title, "", viewURL(destination.Path, scenario, rangeID, "scoutTheme", theme)})
				}
				if destination.Path == "/" || query == "" {
					continue
				}
				page, err := provider.Page(ctx, destination.Path, rangeID, scenario)
				if errors.Is(err, ErrNotFound) {
					continue
				}
				if err != nil {
					return "", nil, "", err
				}
				for _, section := range page.Sections {
					for _, record := range section.Records {
						if record.matches(query) {
							search.Results = append(search.Results, SearchHit{record.Name, page.Title + " / " + section.Title,
								viewURL(destination.Path, scenario, rangeID, "tab", section.ID, "sel", record.ID, "scoutTheme", theme) + "#details"})
						}
					}
				}
			}
			return "search.html", search, "", nil
		}
		page, err := provider.Page(ctx, reqPath, rangeID, scenario)
		if err != nil {
			return "", nil, "", err
		}
		page.Path = reqPath
		if sort := q.Get("sort"); sort != "" && sort != "name" && sort != "status" {
			return "", nil, "unknown sort", nil
		}
		data, err := pageView(page, shellWithMeta(page.Path, page.Title, scenario, rangeID, theme, meta), q)
		if err != nil {
			return "", nil, "", err
		}
		return "page.html", data, "", nil
	}

	mux := http.NewServeMux()
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServer(http.FS(assets))))

	mux.HandleFunc("GET /api/series", func(w http.ResponseWriter, r *http.Request) {
		sp, ok := provider.(SeriesProvider)
		if !ok {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		metric := strings.TrimSpace(q.Get("metric"))
		rangeID := q.Get("range")
		if rangeID == "" {
			rangeID = "live"
		}
		if metric == "" || (rangeID != "live" && rangeID != "1h" && rangeID != "6h" && rangeID != "24h" && rangeID != "7d") {
			http.Error(w, "invalid series parameters", http.StatusBadRequest)
			return
		}
		data, found := sp.QuerySeries(r.Context(), metric, rangeID)
		if !found {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(data)
	})

	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		streamer, ok := provider.(StreamProvider)
		if !ok {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		targetPath := q.Get("path")
		if targetPath == "" {
			targetPath = "/"
		}
		if !strings.HasPrefix(targetPath, "/") || strings.Contains(targetPath, "..") ||
			targetPath == "/events" || strings.HasPrefix(targetPath, "/assets/") || targetPath == "/settings" || targetPath == "/search" {
			http.Error(w, "invalid event stream path", http.StatusBadRequest)
			return
		}

		// Validate initial render before switching to SSE headers.
		tmplName, viewData, badReq, err := buildView(r.Context(), targetPath, q)
		if badReq != "" {
			http.Error(w, badReq, http.StatusBadRequest)
			return
		}
		if err != nil {
			providerError(w, r, err)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		rc := http.NewResponseController(w)

		sendPatch := func(name string, data any) error {
			full, err := renderBytes(name, data)
			if err != nil {
				return err
			}
			frag := extractMainInnerHTML(full)
			if len(frag) == 0 {
				return nil
			}
			payload, err := json.Marshal(struct {
				HTML string `json:"html"`
			}{HTML: string(frag)})
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "event: patch\ndata: %s\n\n", payload); err != nil {
				return err
			}
			return rc.Flush()
		}

		sendTick := func() error {
			sp, ok := provider.(SeriesProvider)
			if !ok {
				return nil
			}
			tick, ok := sp.LatestTick(r.Context())
			if !ok {
				return nil
			}
			payload, err := json.Marshal(tick)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "event: tick\ndata: %s\n\n", payload); err != nil {
				return err
			}
			return rc.Flush()
		}

		if err := sendPatch(tmplName, viewData); err != nil {
			return
		}
		if err := sendTick(); err != nil {
			return
		}

		ticks, unsub := streamer.Subscribe()
		defer unsub()
		keepalive := time.NewTicker(15 * time.Second)
		defer keepalive.Stop()
		lastPatch := time.Now()
		patchInterval := time.Second
		if targetPath == "/" || targetPath == "/system" || strings.HasPrefix(targetPath, "/interfaces/") {
			patchInterval = 2 * time.Second
		}

		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepalive.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				_ = rc.Flush()
			case <-ticks:
				if err := sendTick(); err != nil {
					return
				}
				if time.Since(lastPatch) >= patchInterval {
					name, data, bad, err := buildView(r.Context(), targetPath, q)
					if bad == "" && err == nil {
						if err := sendPatch(name, data); err != nil {
							return
						}
						lastPatch = time.Now()
					}
				}
			}
		}
	})

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		tmplName, viewData, badReq, err := buildView(r.Context(), r.URL.Path, r.URL.Query())
		if badReq != "" {
			http.Error(w, badReq, http.StatusBadRequest)
			return
		}
		if err != nil {
			providerError(w, r, err)
			return
		}
		render(w, tmplName, viewData)
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	}), nil
}

var (
	mainOpenTag  = []byte(`<main id="main" class="content">`)
	mainCloseTag = []byte(`</main>`)
)

func extractMainInnerHTML(doc []byte) []byte {
	start := bytes.Index(doc, mainOpenTag)
	if start < 0 {
		return nil
	}
	rest := doc[start+len(mainOpenTag):]
	end := bytes.Index(rest, mainCloseTag)
	if end < 0 {
		return nil
	}
	return rest[:end]
}

type SearchHit struct{ Title, Context, Href string }
type SearchView struct {
	Shell
	Query   string
	Results []SearchHit
}
