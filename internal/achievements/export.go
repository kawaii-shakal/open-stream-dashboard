package achievements

import (
	"bytes"
	"context"
	"html/template"
	"time"
)

type ExportPayload struct {
	GeneratedAt   string         `json:"generatedAt"`
	ActiveViewers int            `json:"activeViewers"`
	Achievements  []Achievement  `json:"achievements"`
	RecentUnlocks []ViewerUnlock `json:"recentUnlocks"`
}

func (s *Service) BuildExport(ctx context.Context) (ExportPayload, error) {
	active := s.store.CountActiveViewers(ctx, s.opts.Bots)
	achs, err := s.store.ListAchievements(ctx, s.opts.Bots, active)
	if err != nil {
		return ExportPayload{}, err
	}
	unlocks, err := s.store.ListRecentUnlocks(ctx, 100, s.opts.Bots, active)
	if err != nil {
		return ExportPayload{}, err
	}
	return ExportPayload{
		GeneratedAt:   s.opts.Now().UTC().Format(time.RFC3339),
		ActiveViewers: active,
		Achievements:  achs,
		RecentUnlocks: unlocks,
	}, nil
}

var exportHTMLTmpl = template.Must(template.New("achievements-export").Parse(`<!doctype html>
<html lang="ru">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>Достижения зрителей — Open Stream Dashboard</title>
  <style>
    :root { color-scheme: dark; }
    * { box-sizing: border-box; }
    body { margin: 0; padding: 28px; background: #100f16; color: #f2eff8; font-family: "Segoe UI", system-ui, sans-serif; }
    main { max-width: 1080px; margin: 0 auto; }
    h1 { margin: 0 0 6px; font-size: 28px; }
    .meta { color: #a6a0b8; margin: 0 0 24px; font-size: 14px; }
    .grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: 12px; }
    .card { background: #191822; border: 1px solid rgba(255,255,255,.12); border-radius: 14px; padding: 14px; }
    .card.gold { border-color: rgba(251,191,36,.55); }
    .card.silver { border-color: rgba(203,213,225,.45); }
    .card.bronze { border-color: rgba(217,119,6,.45); }
    .top { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
    .icon { font-size: 24px; }
    .rarity { font-size: 12px; color: #abf2d0; font-weight: 700; }
    h2 { margin: 8px 0 4px; font-size: 16px; }
    p { margin: 0; font-size: 13px; color: #c7c1d6; line-height: 1.4; }
    .recent { margin-top: 28px; }
    .recent ul { list-style: none; padding: 0; margin: 12px 0 0; display: grid; gap: 8px; }
    .recent li { background: #191822; border: 1px solid rgba(255,255,255,.08); border-radius: 10px; padding: 10px 14px; font-size: 13px; }
  </style>
</head>
<body>
  <main>
    <h1>Достижения зрителей</h1>
    <p class="meta">Сформировано: {{.GeneratedAt}} · Активных зрителей (без ботов): {{.ActiveViewers}} · Всего достижений: {{len .Achievements}}</p>
    <section class="grid">
      {{range .Achievements}}
      <article class="card {{.Tier}}">
        <div class="top">
          <span class="icon">{{.Icon}}</span>
          <span class="rarity">{{printf "%.1f" .RarityPercent}}% ({{.UnlockedCount}})</span>
        </div>
        <h2>{{if and .Secret (eq .UnlockedCount 0)}}Секретное достижение{{else}}{{.Title}}{{end}}</h2>
        <p>{{if and .Secret (eq .UnlockedCount 0)}}Условие скрыто до первого открытия.{{else}}{{.Description}}{{end}}</p>
      </article>
      {{end}}
    </section>
    {{if .RecentUnlocks}}
    <section class="recent">
      <h2>Недавние открытия</h2>
      <ul>
        {{range .RecentUnlocks}}
        <li>{{.Icon}} <strong>{{.ViewerName}}</strong> — {{.Title}} ({{printf "%.1f" .RarityPercent}}%)</li>
        {{end}}
      </ul>
    </section>
    {{end}}
  </main>
</body>
</html>
`))

func (s *Service) ExportHTML(ctx context.Context) ([]byte, error) {
	payload, err := s.BuildExport(ctx)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := exportHTMLTmpl.Execute(&buf, payload); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
