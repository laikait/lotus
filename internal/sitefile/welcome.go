package sitefile

import (
	"html"
	"strings"
)

// The welcome page: what a visitor sees at a site that has no content yet. The Windows installer's sample site gets one
// ("LOTUS is running"), and so does every site made with an empty web directory (the web admin's "create the web
// directory" and `lotus site add`). It is one self-contained file (no script, no font or image fetched from elsewhere)
// and shows no path, setting or version of the server.

// WelcomeKind picks the words of a welcome page.
type WelcomeKind int

const (
	// WelcomeInstaller is the sample site of the installer: the server itself is running.
	WelcomeInstaller WelcomeKind = iota
	// WelcomeSite is a site that was just made and waits for its content.
	WelcomeSite
)

const welcomeTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>%TITLE%</title>
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'%3E%3Crect width='64' height='64' rx='15' fill='%236d28d9'/%3E%3Cpath d='M32 50C23 40 23 24 32 9c9 15 9 31 0 41z' fill='%23fff'/%3E%3Cpath d='M32 50c-12-4-17-17-15-30 9 5 15 16 15 30zM32 50c12-4 17-17 15-30-9 5-15 16-15 30z' fill='%23ddd6fe'/%3E%3C/svg%3E">
<style>
*{box-sizing:border-box}
html,body{margin:0;min-height:100%}
body{min-height:100vh;display:flex;flex-direction:column;color:#e9e5f7;font-family:"Segoe UI",system-ui,-apple-system,"Helvetica Neue",Arial,sans-serif;line-height:1.55;background:radial-gradient(1100px 620px at 50% -12%,#5b2bbd 0%,rgba(91,43,189,0) 62%),linear-gradient(180deg,#160b33 0%,#0d0721 100%)}
main{flex:1;display:flex;align-items:center;justify-content:center;padding:48px 20px}
.wrap{width:100%;max-width:880px;text-align:center}
.logo{width:84px;height:84px;margin:0 auto 22px;display:block;filter:drop-shadow(0 10px 28px rgba(124,58,237,.55))}
.pill{display:inline-flex;align-items:center;gap:8px;padding:5px 14px;border-radius:999px;background:rgba(74,222,128,.12);border:1px solid rgba(74,222,128,.35);color:#86efac;font-size:13px;font-weight:600;letter-spacing:.02em}
.pill i{width:8px;height:8px;border-radius:50%;background:#4ade80;box-shadow:0 0 0 4px rgba(74,222,128,.18)}
h1{margin:20px 0 10px;font-size:clamp(32px,6vw,52px);line-height:1.1;font-weight:800;letter-spacing:-.02em;color:#fff;overflow-wrap:anywhere}
.lead{margin:0 auto;max-width:34em;font-size:clamp(16px,2.2vw,19px);color:#c9c1e6}
.steps{display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:16px;margin:44px 0 8px;padding:0;list-style:none;text-align:left;counter-reset:s}
.steps li{position:relative;padding:22px 20px 20px;border-radius:16px;background:rgba(255,255,255,.06);border:1px solid rgba(255,255,255,.1);counter-increment:s}
.steps li:before{content:counter(s);display:grid;place-items:center;width:30px;height:30px;margin-bottom:12px;border-radius:50%;background:linear-gradient(135deg,#8b5cf6,#6d28d9);color:#fff;font-weight:700;font-size:14px}
.steps b{display:block;margin-bottom:4px;color:#fff;font-size:16px}
.steps span{color:#b9b0da;font-size:14px}
.meta{margin:26px 0 0;color:#8f86b5;font-size:13px}
footer{padding:20px;text-align:center;color:#8f86b5;font-size:13px;border-top:1px solid rgba(255,255,255,.08)}
footer b{color:#c9c1e6;letter-spacing:.12em}
@media (prefers-reduced-motion:no-preference){.logo{animation:float 6s ease-in-out infinite}@keyframes float{50%{transform:translateY(-6px)}}}
</style>
</head>
<body>
<main>
<div class="wrap">
<svg class="logo" viewBox="0 0 64 64" role="img" aria-label="LOTUS"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#8b5cf6"/><stop offset="1" stop-color="#5b21b6"/></linearGradient></defs><rect width="64" height="64" rx="15" fill="url(#g)"/><g transform="translate(0 2)"><path d="M32 50C14 50 8 36 8 30c10 2 18 8 24 20z" fill="#c4b5fd" transform="rotate(-8 32 50)"/><path d="M32 50c18 0 24-14 24-20-10 2-18 8-24 20z" fill="#c4b5fd" transform="rotate(8 32 50)"/><path d="M32 50C20 46 15 33 17 20c9 5 15 16 15 30z" fill="#ddd6fe"/><path d="M32 50c12-4 17-17 15-30-9 5-15 16-15 30z" fill="#ddd6fe"/><path d="M32 50C23 40 23 24 32 9c9 15 9 31 0 41z" fill="#fff"/><path d="M10 53q22 8 44 0-22 4-44 0z" fill="#a78bfa"/></g></svg>
<span class="pill"><i></i>Online</span>
<h1>%HEADING%</h1>
<p class="lead">%LEAD%</p>
<ol class="steps">
<li><b>%S1T%</b><span>%S1%</span></li>
<li><b>%S2T%</b><span>%S2%</span></li>
<li><b>%S3T%</b><span>%S3%</span></li>
</ol>
%META%</div>
</main>
<footer>Powered by <b>LOTUS</b> web server</footer>
</body>
</html>
`

// WelcomePage returns the welcome page for a kind. For WelcomeSite, name is the site's host name (it is HTML-escaped).
// With php the page prints the PHP version, so it is a page for index.php, not index.html.
func WelcomePage(kind WelcomeKind, name string, php bool) string {
	var heading, lead, s1t, s1, s2t, s2, s3t, s3, title string
	switch kind {
	case WelcomeSite:
		n := html.EscapeString(name)
		title, heading = n+" is ready", n+" is ready"
		lead = "This site is set up on LOTUS and is waiting for its content."
		s1t, s1 = "Upload your website", "Copy your files into this site's web directory."
		s2t, s2 = "Point your domain", "Set your domain's DNS record to this server's address."
		s3t, s3 = "Go live", "Replace this page with your own index file. It appears at once."
	default:
		title, heading = "LOTUS is running", "LOTUS is running"
		lead = "Your web server is installed and answering requests."
		s1t, s1 = "Open the LOTUS admin", "Sign in to manage sites, listeners, PHP and more."
		s2t, s2 = "Add your website", "Create a site and point your domain to this server."
		s3t, s3 = "Upload your files", "Put your pages in the site's web directory and replace this page."
	}
	meta := ""
	if php {
		meta = `<p class="meta">PHP <?php echo htmlspecialchars(PHP_VERSION); ?> is ready on this site.</p>` + "\n"
	}
	r := strings.NewReplacer("%TITLE%", title, "%HEADING%", heading, "%LEAD%", lead,
		"%S1T%", s1t, "%S1%", s1, "%S2T%", s2t, "%S2%", s2, "%S3T%", s3t, "%S3%", s3, "%META%", meta)
	return r.Replace(welcomeTemplate)
}
