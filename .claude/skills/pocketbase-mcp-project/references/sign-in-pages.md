# Redesign the sign-in pages

People see these pages when they connect an AI app: a consent page with a sign-in form, and an error page. A third page lists their connected apps and API keys. Make them look like the project's own app, so people recognise where they are typing their password.

Put the files in `mcp_ui`, next to `pb_hooks`. In the image that is `/pb/mcp_ui`. Every file is optional, and a missing one uses the built-in version. Start from `examples/project/mcp_ui` in the image's repository.

| File | Purpose |
|---|---|
| `theme.css` | Added after the built-in styles, on every page |
| `consent.html` | Replaces the consent page |
| `connections.html` | Replaces the connected-apps page |
| `error.html` | Replaces the error page |
| `assets/` | Images and fonts, served at `/api/mcp/ui/`. Public, so nothing private goes here |

## Steps

1. Find the project's design first: its colours, font, corner radius, logo, tone of voice and language. Use its design tokens or stylesheet if it has them. Ask only if there is nothing to find.
2. Try `theme.css` alone. It is enough for most projects, and it cannot break the page.
3. Write `consent.html` only for a logo, other wording, another language or another layout.
4. Look at the result with sample data. Start the server with `--dev`, then open `/api/mcp/ui-preview/consent`, `/api/mcp/ui-preview/connections` and `/api/mcp/ui-preview/error`. Files are read again on each request.
5. Check it in light and dark mode, at phone width, with the keyboard, and with a long app name.

## Variables for theme.css

`--mcp-font`, `--mcp-bg`, `--mcp-card`, `--mcp-text`, `--mcp-muted`, `--mcp-border`, `--mcp-accent`, `--mcp-accent-text`, `--mcp-danger`, `--mcp-radius`

```css
:root {
  --mcp-accent: light-dark(#0b6b4b, #7fdcb6); /* light, dark */
  --mcp-accent-text: light-dark(#fff, #06291d);
}
```

For a design with only one mode, set `color-scheme: light` and plain colours. The form uses the classes `mcp-actions`, `mcp-approve`, `mcp-deny`, `mcp-problem`, `mcp-status`, `mcp-link` and `mcp-providers`. The connected-apps page adds `mcp-list` and `mcp-check`.

## Values for consent.html

The pages are Go `html/template` files, which escape values by themselves.

| Value | Meaning |
|---|---|
| `{{.ClientName}}` | Name the app gives itself. It can be false |
| `{{.ClientHost}}` | Address the app comes from |
| `{{.RedirectHost}}` | Where the person goes afterwards |
| `{{.Profile}}`, `{{.Scopes}}` | Profile name, and the list of scopes |
| `{{template "head" .}}` | Styles and meta tags. Put it in `<head>` |
| `{{template "signin-form" .}}` | Sign-in fields, error message and both buttons |

`connections.html` must include `{{template "head" .}}` and `{{template "connections" .}}`, which holds the sign-in form, the list and the form for new keys. It also has `{{.Endpoint}}`, the address to add in an AI app, and `{{.Profile}}`.

`error.html` has `{{.Message}}` and `{{template "head" .}}`.

To explain scopes in plain words:

```html
{{range .Scopes}}<li>{{if eq . "posts:read"}}Read your posts{{else}}{{.}}{{end}}</li>{{end}}
```

## Rules

- The consent page must show `ClientHost`, `RedirectHost` and every scope, and include `head` and `signin-form`. The server refuses to start otherwise. Do not hide them with CSS either: they are how people notice a fake app.
- Use `signin-form` instead of writing your own form. New sign-in methods then appear without changes. Its texts are in English for now.
- Pages can load images and fonts only from this server. Inline scripts and styles need `nonce="{{.Nonce}}"`, and `style="..."` attributes do not work.
- An unknown file name in `mcp_ui` stops startup, so a typing mistake is noticed.
