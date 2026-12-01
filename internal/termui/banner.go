package termui

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"web2pc/internal/netinfo"

	qrcode "github.com/skip2/go-qrcode"
)

// BannerData holds startup metadata rendered inside the terminal access box.
type BannerData struct {
	Version    string
	Platform   string
	Mode       string
	Project    string
	ConfigPath string
	NoTunnel   bool
	ShowQR     bool
	Access     netinfo.AccessInfo
}

// PrintBanner renders the startup access table and optional QR code box to w.
func PrintBanner(w io.Writer, d BannerData) {
	lines := buildInfoLines(d)
	printBox(w, fmt.Sprintf("web2pc v%s (%s)", d.Version, d.Platform), lines)
	if d.ShowQR && d.Access.QRURL != "" {
		printQRBox(w, d.Access.QRURL, d.Access.LAN)
	}
}

func buildInfoLines(d BannerData) []string {
	stack := "IPv4 + IPv6"
	if !d.Access.DualStack {
		stack = "Single-Stack"
	}
	scope := "Loopback only (pass -lan for LAN + mobile QR)"
	if d.Access.LAN {
		scope = "Whole LAN (" + stack + ")"
	}
	lines := []string{
		fmt.Sprintf("Mode       : %s  |  Port: %d  |  Access: %s", d.Mode, d.Access.Port, scope),
		fmt.Sprintf("Workspace  : %s", d.Project),
	}
	if d.ConfigPath != "" {
		lines = append(lines, fmt.Sprintf("Config     : %s", d.ConfigPath))
	}
	if d.NoTunnel {
		lines = append(lines, "Tunnel     : disabled (-no-tunnel)")
	}
	lines = append(lines, "---")
	lines = appendURLRows(lines, "Local", d.Access.LocalURLs)
	lines = appendURLRows(lines, "Hostname", d.Access.HostnameURLs)
	lines = appendURLRows(lines, "LAN IPv4", d.Access.LANIPv4URLs)
	lines = appendURLRows(lines, "LAN IPv6", d.Access.LANIPv6URLs)
	return lines
}

func appendURLRows(lines []string, label string, urls []string) []string {
	for i, u := range urls {
		tag := label
		if i > 0 {
			tag = ""
		}
		lines = append(lines, fmt.Sprintf("%-10s : %s", tag, u))
	}
	return lines
}

func printBox(w io.Writer, title string, lines []string) {
	width := utf8.RuneCountInString(title) + 4
	for _, l := range lines {
		if l != "---" {
			width = max(width, utf8.RuneCountInString(l))
		}
	}
	width = max(width, 54)

	header := " " + title + " "
	hLen := utf8.RuneCountInString(header)
	fmt.Fprintf(w, "\n╭─%s%s╮\n", header, strings.Repeat("─", max(0, width-hLen+1)))
	for _, l := range lines {
		if l == "---" {
			fmt.Fprintf(w, "├%s┤\n", strings.Repeat("─", width+2))
			continue
		}
		pad := max(0, width-utf8.RuneCountInString(l))
		fmt.Fprintf(w, "│ %s%s │\n", l, strings.Repeat(" ", pad))
	}
	fmt.Fprintf(w, "╰%s╯\n", strings.Repeat("─", width+2))
}

func printQRBox(w io.Writer, url string, isLAN bool) {
	qrLines, err := renderHalfBlockQR(url)
	if err != nil {
		return
	}
	title := "Scan to Open WebUI"
	if !isLAN {
		title = "Local QR (use -lan for phone access)"
	}
	all := make([]string, 0, len(qrLines)+2)
	all = append(all, qrLines...)
	all = append(all, "---", url)
	printBox(w, title, all)
}

func renderHalfBlockQR(content string) ([]string, error) {
	q, err := qrcode.New(content, qrcode.Low)
	if err != nil {
		return nil, err
	}
	q.DisableBorder = false
	bm := q.Bitmap()
	rows := make([]string, 0, (len(bm)+1)/2)
	for y := 0; y < len(bm); y += 2 {
		var sb strings.Builder
		for x := range len(bm[y]) {
			top := bm[y][x]
			bot := false
			if y+1 < len(bm) {
				bot = bm[y+1][x]
			}
			sb.WriteString(halfBlockCell(top, bot))
		}
		rows = append(rows, sb.String())
	}
	return rows, nil
}

func halfBlockCell(top, bot bool) string {
	// Light background (inverted) modules render cleanly on dark terminals via standard UTF-8 blocks.
	switch {
	case !top && !bot:
		return "█"
	case !top && bot:
		return "▀"
	case top && !bot:
		return "▄"
	default:
		return " "
	}
}

