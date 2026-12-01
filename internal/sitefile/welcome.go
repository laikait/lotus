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
body{min-height:100vh;display:flex;flex-direction:column;background:#fff;color:#1f2937;font-family:"Segoe UI",system-ui,-apple-system,"Helvetica Neue",Arial,sans-serif;line-height:1.6}
header{padding:18px 28px;border-bottom:1px solid #e5e7eb;display:flex;align-items:center;gap:10px;font-weight:700;letter-spacing:.14em;font-size:14px;color:#111827}
.logo{width:26px;height:26px;display:block}
main{flex:1;display:flex;align-items:center;justify-content:center;padding:56px 24px}
.wrap{width:100%;max-width:760px}
.status{margin:0 0 14px;font-size:13px;font-weight:600;letter-spacing:.06em;color:#6d28d9}
h1{margin:0 0 12px;font-size:clamp(30px,5vw,42px);line-height:1.15;font-weight:700;color:#111827;overflow-wrap:anywhere}
.lead{margin:0 0 36px;max-width:36em;font-size:17px;color:#4b5563}
.steps{display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));margin:0;padding:0;list-style:none;border:1px solid #e5e7eb;border-radius:8px;counter-reset:s}
.steps li{padding:20px;border-left:1px solid #e5e7eb;counter-increment:s}
.steps li:first-child{border-left:0}
.steps li:before{content:counter(s);display:block;margin-bottom:8px;font-size:13px;font-weight:700;color:#6d28d9}
.steps b{display:block;margin-bottom:4px;font-size:15px;color:#111827}
.steps span{font-size:14px;color:#4b5563}
.meta{margin:20px 0 0;font-size:14px;color:#6b7280}
footer{padding:18px 28px;border-top:1px solid #e5e7eb;font-size:13px;color:#6b7280}
footer b{color:#374151;letter-spacing:.1em}
@media (max-width:620px){.steps li{border-left:0;border-top:1px solid #e5e7eb}.steps li:first-child{border-top:0}}
</style>
</head>
<body>
<header><svg class="logo" viewBox="0 0 64 64" role="img" aria-label="LOTUS"><rect width="64" height="64" rx="15" fill="#6d28d9"/><g transform="translate(0 2)"><path d="M32 50C14 50 8 36 8 30c10 2 18 8 24 20z" fill="#c4b5fd" transform="rotate(-8 32 50)"/><path d="M32 50c18 0 24-14 24-20-10 2-18 8-24 20z" fill="#c4b5fd" transform="rotate(8 32 50)"/><path d="M32 50C20 46 15 33 17 20c9 5 15 16 15 30z" fill="#ddd6fe"/><path d="M32 50c12-4 17-17 15-30-9 5-15 16-15 30z" fill="#ddd6fe"/><path d="M32 50C23 40 23 24 32 9c9 15 9 31 0 41z" fill="#fff"/></g></svg>LOTUS</header>
<main>
<div class="wrap">
<p class="status">Online</p>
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
