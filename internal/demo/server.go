package demo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/mihakralj/vyview/internal/aidiag"
	"github.com/mihakralj/vyview/internal/auth"
)

//go:embed templates/*.html assets/*
var files embed.FS

var (
	assetVersion string
	assetETags   map[string]string
)

func init() {
	assetETags = make(map[string]string)
	assetsFS, err := fs.Sub(files, "assets")
	if err != nil {
		return
	}
	bundle := sha256.New()
	_ = fs.WalkDir(assetsFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(assetsFS, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		assetETags[p] = `"` + hex.EncodeToString(sum[:8]) + `"`
		_, _ = bundle.Write([]byte(p))
		_, _ = bundle.Write(sum[:])
		return nil
	})
	assetVersion = hex.EncodeToString(bundle.Sum(nil)[:6])
}

func Handler() (http.Handler, error) {
	return HandlerWithProvider(Fixtures{})
}

func HandlerWithProvider(provider Provider) (http.Handler, error) {
	tmpl, err := template.ParseFS(files, "templates/*.html")
	if err != nil {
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
		if rangeID != "live" && rangeID != "1h" && rangeID != "6h" && rangeID != "24h" && rangeID != "7d" && rangeID != "30d" && rangeID != "90d" {
			return "", nil, "unknown range", nil
		}
		if !meta.Live && (rangeID == "live" || rangeID == "30d" || rangeID == "90d") {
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
				if meta.HiddenPaths[destination.Path] {
					continue
				}
				if matches(query, destination.Title, destination.Path) {
					search.Results = append(search.Results, SearchHit{destination.Title, "", viewURL(destination.Path, scenario, rangeID, "scoutTheme", theme)})
				}
				if destination.Path == "/" || destination.Path == "/ai-diagnostics" || query == "" {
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
		if reqPath == "/ai-diagnostics" {
			return "ai.html", AIView{
				Shell: shellWithMeta(reqPath, "AI Diagnostics", scenario, rangeID, theme, meta),
				CSRF:  auth.CSRFFromContext(ctx),
			}, "", nil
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
	aiHandler, err := aidiag.NewHandler(func(ctx context.Context) (aidiag.Snapshot, error) {
		if source, ok := provider.(DiagnosticContextProvider); ok {
			return source.DiagnosticContext(ctx)
		}
		return aidiag.Snapshot{}, errors.New("provider does not supply diagnostic context")
	})
	if err != nil {
		return nil, err
	}
	mux.Handle("GET /api/ai/", aiHandler)
	mux.Handle("POST /api/ai/", aiHandler)
	assetServer := http.StripPrefix("/assets/", http.FileServer(http.FS(assets)))
	mux.HandleFunc("GET /assets/", func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(path.Clean(r.URL.Path), "/assets/")
		if etag, ok := assetETags[rel]; ok {
			w.Header().Set("ETag", etag)
			if strings.HasPrefix(rel, "fonts/") || r.URL.Query().Get("v") != "" {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "public, max-age=3600")
			}
			if inm := r.Header.Get("If-None-Match"); inm != "" && strings.Contains(inm, etag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		assetServer.ServeHTTP(w, r)
	})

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
		if metric == "" || (rangeID != "live" && rangeID != "1h" && rangeID != "6h" && rangeID != "24h" && rangeID != "7d" && rangeID != "30d" && rangeID != "90d") {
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

	mux.HandleFunc("GET /api/export", func(w http.ResponseWriter, r *http.Request) {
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
		format := strings.ToLower(strings.TrimSpace(q.Get("format")))
		if format == "" {
			format = "csv"
		}
		if metric == "" || (format != "csv" && format != "json") ||
			(rangeID != "live" && rangeID != "1h" && rangeID != "6h" && rangeID != "24h" && rangeID != "7d" && rangeID != "30d" && rangeID != "90d") {
			http.Error(w, "invalid export parameters", http.StatusBadRequest)
			return
		}
		data, found := sp.QuerySeries(r.Context(), metric, rangeID)
		if !found {
			http.NotFound(w, r)
			return
		}
		safeName := strings.NewReplacer(":", "-", "/", "-", " ", "_").Replace(metric)
		w.Header().Set("Cache-Control", "no-store")
		if format == "json" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="vyview-%s-%s.json"`, safeName, rangeID))
			_ = json.NewEncoder(w).Encode(data)
			return
		}
		// Marshal-roundtrip to a generic columnar shape so demo stays decoupled from ring package.
		raw, err := json.Marshal(data)
		if err != nil {
			http.Error(w, "export error", http.StatusInternalServerError)
			return
		}
		var col struct {
			Unit   string `json:"unit"`
			Series []struct {
				Label string `json:"label"`
			} `json:"series"`
			Timestamps []float64   `json:"timestamps"`
			Values     [][]float64 `json:"values"`
		}
		if err := json.Unmarshal(raw, &col); err != nil {
			http.Error(w, "export error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="vyview-%s-%s.csv"`, safeName, rangeID))
		var hdr strings.Builder
		hdr.WriteString("timestamp_utc")
		for i, s := range col.Series {
			lbl := s.Label
			if lbl == "" {
				lbl = fmt.Sprintf("series_%d", i+1)
			}
			if col.Unit != "" {
				lbl += "_" + col.Unit
			}
			hdr.WriteByte(',')
			hdr.WriteString(strings.NewReplacer(",", "_", "\n", "", "\r", "").Replace(lbl))
		}
		hdr.WriteByte('\n')
		_, _ = w.Write([]byte(hdr.String()))
		for i, ts := range col.Timestamps {
			var line strings.Builder
			line.WriteString(time.UnixMilli(int64(ts * 1000)).UTC().Format(time.RFC3339))
			for s := range col.Values {
				line.WriteByte(',')
				if i < len(col.Values[s]) {
					fmt.Fprintf(&line, "%.4g", col.Values[s][i])
				}
			}
			line.WriteByte('\n')
			_, _ = w.Write([]byte(line.String()))
		}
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

		var lastFragHash [32]byte
		var hasLastFrag bool

		renderFrag := func(name string, data any) ([]byte, [32]byte, error) {
			full, err := renderBytes(name, data)
			if err != nil {
				return nil, [32]byte{}, err
			}
			frag := extractMainInnerHTML(full)
			if len(frag) == 0 {
				return nil, [32]byte{}, nil
			}
			var shared Shell
			switch view := data.(type) {
			case OverviewView:
				shared = view.Shell
			case PageView:
				shared = view.Shell
			default:
				return nil, [32]byte{}, fmt.Errorf("unsupported streaming view %T", data)
			}
			rail, err := renderBytes("rail", shared)
			if err != nil {
				return nil, [32]byte{}, err
			}
			payload, err := json.Marshal(struct {
				HTML string `json:"html"`
				Rail string `json:"rail"`
			}{HTML: string(frag), Rail: string(rail)})
			if err != nil {
				return nil, [32]byte{}, err
			}
			return payload, sha256.Sum256(payload), nil
		}

		sendPatch := func(name string, data any, force bool) error {
			frag, h, err := renderFrag(name, data)
			if err != nil || len(frag) == 0 {
				return err
			}
			if !force && hasLastFrag && h == lastFragHash {
				return nil
			}
			lastFragHash = h
			hasLastFrag = true
			if _, err := fmt.Fprintf(w, "event: patch\ndata: %s\n\n", frag); err != nil {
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

		if err := sendTick(); err != nil {
			return
		}
		if q.Get("skip_init") == "1" {
			// Record initial fragment hash without re-sending the HTML that the browser just loaded.
			if frag, h, err := renderFrag(tmplName, viewData); err == nil && len(frag) > 0 {
				lastFragHash = h
				hasLastFrag = true
			}
		} else {
			if err := sendPatch(tmplName, viewData, true); err != nil {
				return
			}
		}

		ticks, unsub := streamer.Subscribe()
		defer unsub()
		keepalive := time.NewTicker(15 * time.Second)
		defer keepalive.Stop()
		lastPatch := time.Now()
		patchInterval := 5 * time.Second
		if targetPath == "/" || targetPath == "/interfaces" || targetPath == "/system" || strings.HasPrefix(targetPath, "/interfaces/") {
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
					if errors.Is(err, ErrNotFound) {
						name = "page.html"
						var meta ShellMeta
						if mp, ok := provider.(MetaProvider); ok {
							meta = mp.Meta(r.Context())
						}
						data = PageView{
							Shell: shellWithMeta(targetPath, "Source unavailable", "", q.Get("range"), q.Get("scoutTheme"), meta),
							Page: Page{
								Path: targetPath, Title: "Source unavailable",
								Description: "This view no longer has current source readings. Available views remain in navigation.",
								Source:      "Collector availability",
							},
						}
						err = nil
					}
					if bad == "" && err == nil {
						if err := sendPatch(name, data, false); err != nil {
							return
						}
						lastPatch = time.Now()
					} else if err != nil {
						log.Printf("refresh snapshot for %s: %v", targetPath, err)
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
