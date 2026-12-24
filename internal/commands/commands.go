package commands

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/color/palette"
	"image/draw"
	"image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"foundphoenix/internal/store"
)

type Notifier func(title, body string)

type Handler struct {
	store      *store.Store
	dataDir    string
	notify     Notifier
	httpClient *http.Client
}

func New(st *store.Store, dataDir string, notify Notifier) *Handler {
	return &Handler{
		store:   st,
		dataDir: dataDir,
		notify:  notify,
		httpClient: &http.Client{
			Timeout: 25 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // Direct upstream, never loop into local proxy
			},
		},
	}
}

func (h *Handler) Notify(title, body string) {
	if h.notify != nil {
		h.notify(title, body)
	}
}

// DiscordAPI performs an authenticated request to Discord REST API using the in-memory token.
func (h *Handler) DiscordAPI(method, apiPath string, body any) ([]byte, int, error) {
	tok := h.store.GetAuthToken()
	if tok == "" {
		return nil, 0, fmt.Errorf("auth token not yet captured (send any action in Phoenix first)")
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "https://discord.com/api/v9"+apiPath, reader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", tok)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) DiscordPhoenix/2.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return out, resp.StatusCode, nil
}

// UploadFileToChannel uploads a generated image/GIF file to a Discord channel.
func (h *Handler) UploadFileToChannel(channelID, filename, caption string, fileBytes []byte) error {
	tok := h.store.GetAuthToken()
	if tok == "" {
		return fmt.Errorf("missing auth token")
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	payload := map[string]any{
		"content": caption,
	}
	pj, _ := json.Marshal(payload)
	_ = mw.WriteField("payload_json", string(pj))

	fw, err := mw.CreateFormFile("files[0]", filename)
	if err != nil {
		return err
	}
	if _, err := fw.Write(fileBytes); err != nil {
		return err
	}
	_ = mw.Close()

	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("https://discord.com/api/v9/channels/%s/messages", channelID), &body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", tok)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) DiscordPhoenix/2.0")

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("upload status %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

// ReadAllNotifications acknowledges all tracked unread channels in batches of 100.
func (h *Handler) ReadAllNotifications() (int, error) {
	type readState struct {
		ChannelID string `json:"channel_id"`
		MessageID string `json:"message_id"`
	}
	var states []readState
	h.store.WithRLock(func(st *store.Store) {
		for chID, msgID := range st.UnreadChans {
			if chID != "" && msgID != "" {
				states = append(states, readState{ChannelID: chID, MessageID: msgID})
			}
		}
	})
	if len(states) == 0 {
		return 0, nil
	}

	acked := 0
	for i := 0; i < len(states); i += 100 {
		end := i + 100
		if end > len(states) {
			end = len(states)
		}
		batch := states[i:end]
		_, status, err := h.DiscordAPI(http.MethodPost, "/read-states/ack-bulk", map[string]any{
			"read_states": batch,
		})
		if err != nil {
			return acked, err
		}
		if status < 300 {
			acked += len(batch)
			h.store.WithLock(func(st *store.Store) {
				for _, b := range batch {
					delete(st.UnreadChans, b.ChannelID)
				}
			})
		}
	}
	h.Notify("ReadAllNotifications", fmt.Sprintf("Отмечено прочитанными каналов: %d", acked))
	return acked, nil
}

// TranslateText translates text via Google Translate's public gtx endpoint (no API key required).
func (h *Handler) TranslateText(text, targetLang string) (string, error) {
	res, _, err := h.TranslateWithDetect(text, targetLang)
	return res, err
}

// TranslateWithDetect returns (translatedText, detectedSourceLang, error) with a tight timeout for real-time chat.
func (h *Handler) TranslateWithDetect(text, targetLang string) (string, string, error) {
	if targetLang == "" {
		targetLang = "ru"
	}
	u := fmt.Sprintf(
		"https://translate.googleapis.com/translate_a/single?client=gtx&sl=auto&tl=%s&dt=t&q=%s",
		url.QueryEscape(targetLang),
		url.QueryEscape(text),
	)
	cli := &http.Client{
		Timeout:   2200 * time.Millisecond,
		Transport: h.httpClient.Transport,
	}
	resp, err := cli.Get(u)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "", err
	}
	var parsed []any
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed) == 0 {
		return "", "", fmt.Errorf("translate parse error")
	}
	chunks, ok := parsed[0].([]any)
	if !ok {
		return "", "", fmt.Errorf("unexpected translate response")
	}
	var sb strings.Builder
	for _, c := range chunks {
		arr, ok := c.([]any)
		if ok && len(arr) > 0 {
			if s, ok2 := arr[0].(string); ok2 {
				sb.WriteString(s)
			}
		}
	}
	srcLang := ""
	if len(parsed) > 2 {
		srcLang, _ = parsed[2].(string)
	}
	return sb.String(), srcLang, nil
}

// DownloadAttachments downloads all attachments (images, videos, voice messages) from a cached message.
func (h *Handler) DownloadAttachments(msg *store.CachedMessage) ([]string, error) {
	if msg == nil || len(msg.Attachments) == 0 {
		return nil, fmt.Errorf("в этом сообщении нет вложений")
	}
	dir := filepath.Join(h.dataDir, "downloads", msg.ChannelID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	var saved []string
	for _, att := range msg.Attachments {
		dlURL := att.URL
		if dlURL == "" {
			dlURL = att.ProxyURL
		}
		if dlURL == "" {
			continue
		}
		resp, err := h.httpClient.Get(dlURL)
		if err != nil {
			continue
		}
		name := filepath.Base(att.Filename)
		if name == "" || name == "." {
			name = att.ID + ".bin"
		}
		outPath := filepath.Join(dir, msg.ID+"_"+name)
		f, err := os.Create(outPath)
		if err == nil {
			_, _ = io.Copy(f, resp.Body)
			_ = f.Close()
			saved = append(saved, outPath)
		}
		_ = resp.Body.Close()
	}
	h.Notify("DownloadAllAttachments", fmt.Sprintf("Скачано файлов: %d → %s", len(saved), dir))
	return saved, nil
}

// ExportMessage saves a cached message as Markdown + JSON in data/exports/.
func (h *Handler) ExportMessage(msg *store.CachedMessage) (string, error) {
	if msg == nil {
		return "", fmt.Errorf("сообщение не найдено в кэше")
	}
	dir := filepath.Join(h.dataDir, "exports")
	_ = os.MkdirAll(dir, 0755)
	mdPath := filepath.Join(dir, fmt.Sprintf("msg_%s.md", msg.ID))
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# Message %s\n\n", msg.ID))
	sb.WriteString(fmt.Sprintf("- **Author:** %s (`%s`)\n", msg.AuthorName, msg.AuthorID))
	sb.WriteString(fmt.Sprintf("- **Channel:** `%s`\n", msg.ChannelID))
	sb.WriteString(fmt.Sprintf("- **Time:** %s\n\n", msg.Timestamp.Format(time.RFC3339)))
	sb.WriteString("## Content\n\n")
	sb.WriteString(msg.Content + "\n")
	if len(msg.Attachments) > 0 {
		sb.WriteString("\n## Attachments\n\n")
		for _, a := range msg.Attachments {
			sb.WriteString(fmt.Sprintf("- [%s](%s) (%d bytes)\n", a.Filename, a.URL, a.Size))
		}
	}
	if err := os.WriteFile(mdPath, []byte(sb.String()), 0644); err != nil {
		return "", err
	}
	h.Notify("ExportMessages", "Сохранено: "+mdPath)
	return mdPath, nil
}

// PreviewZip downloads a zip attachment (up to 25 MB) and returns its file listing.
func (h *Handler) PreviewZip(att store.Attachment) ([]string, error) {
	if att.Size > 25*1024*1024 {
		return nil, fmt.Errorf("архив больше 25 МБ")
	}
	resp, err := h.httpClient.Get(att.URL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 25*1024*1024))
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, f := range zr.File {
		entries = append(entries, fmt.Sprintf("%s (%d B)", f.Name, f.UncompressedSize64))
		if len(entries) >= 40 {
			entries = append(entries, fmt.Sprintf("... всего файлов: %d", len(zr.File)))
			break
		}
	}
	return entries, nil
}

// ReverseImageLinks generates Google Lens, Yandex Images, and SauceNAO search URLs.
func ReverseImageLinks(imageURL string) string {
	enc := url.QueryEscape(imageURL)
	return fmt.Sprintf("Google Lens: https://lens.google.com/uploadbyurl?url=%s\nYandex: https://yandex.com/images/search?rpt=imageview&url=%s\nSauceNAO: https://saucenao.com/search.php?url=%s", enc, enc, enc)
}

func (h *Handler) fetchImage(imgURL string) (image.Image, error) {
	if imgURL == "" {
		return nil, fmt.Errorf("empty url")
	}
	resp, err := h.httpClient.Get(imgURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	img, _, err := image.Decode(resp.Body)
	return img, err
}

func avatarURL(userID, avatarHash string) string {
	if userID == "" || avatarHash == "" {
		return ""
	}
	return fmt.Sprintf("https://cdn.discordapp.com/avatars/%s/%s.png?size=256", userID, avatarHash)
}

// GenerateQuotePNG renders a dark stylized quote card PNG for the Quoter plugin.
func (h *Handler) GenerateQuotePNG(msg *store.CachedMessage) ([]byte, error) {
	const W, H = 760, 280
	canvas := image.NewRGBA(image.Rect(0, 0, W, H))

	// Rich dark gradient background
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			t := float64(x) / float64(W)
			r := uint8(18 + t*20)
			g := uint8(19 + t*14)
			b := uint8(26 + t*30)
			canvas.SetRGBA(x, y, color.RGBA{r, g, b, 255})
		}
	}

	// Left accent stripe (Discord blurple -> phoenix orange gradient)
	for y := 0; y < H; y++ {
		t := float64(y) / float64(H)
		r := uint8(255*(1-t) + 88*t)
		g := uint8(115*(1-t) + 101*t)
		b := uint8(55*(1-t) + 242*t)
		for x := 0; x < 8; x++ {
			canvas.SetRGBA(x, y, color.RGBA{r, g, b, 255})
		}
	}

	// Circular avatar on the left
	avSize := 160
	avX, avY := 36, (H-avSize)/2
	avImg, err := h.fetchImage(avatarURL(msg.AuthorID, msg.AuthorAvatar))
	if err == nil && avImg != nil {
		scaled := image.NewRGBA(image.Rect(0, 0, avSize, avSize))
		xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), avImg, avImg.Bounds(), draw.Over, nil)
		cx, cy, rad := float64(avSize)/2, float64(avSize)/2, float64(avSize)/2
		for y := 0; y < avSize; y++ {
			for x := 0; x < avSize; x++ {
				dx, dy := float64(x)-cx, float64(y)-cy
				if dx*dx+dy*dy <= rad*rad {
					canvas.SetRGBA(avX+x, avY+y, scaled.RGBAAt(x, y))
				}
			}
		}
	} else {
		// Fallback colored circle
		cx, cy, rad := float64(avSize)/2, float64(avSize)/2, float64(avSize)/2
		for y := 0; y < avSize; y++ {
			for x := 0; x < avSize; x++ {
				dx, dy := float64(x)-cx, float64(y)-cy
				if dx*dx+dy*dy <= rad*rad {
					canvas.SetRGBA(avX+x, avY+y, color.RGBA{88, 101, 242, 255})
				}
			}
		}
	}

	// Draw wrapped quote text (crisp Cyrillic+Latin TrueType font from Windows)
	quoteText := fmt.Sprintf("\"%s\"", strings.TrimSpace(msg.Content))
	if len([]rune(quoteText)) > 200 {
		quoteText = string([]rune(quoteText)[:197]) + "...\""
	}
	lines := wrapText(quoteText, 30)
	if len(lines) > 5 {
		lines = lines[:5]
	}

	titleFace := loadSystemFont(22)
	metaFace := loadSystemFont(13)

	textX := 224
	startY := 72
	for i, line := range lines {
		drawTextWithFace(canvas, textX, startY+i*30, line, color.RGBA{242, 243, 245, 255}, titleFace)
	}

	// Author & date footer
	footer := fmt.Sprintf("— %s  •  %s", msg.AuthorName, msg.Timestamp.Format("2006-01-02"))
	drawTextWithFace(canvas, textX, H-42, footer, color.RGBA{175, 182, 198, 255}, metaFace)
	drawTextWithFace(canvas, W-112, H-20, "FoundPhoenix", color.RGBA{255, 130, 75, 220}, metaFace)

	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// GeneratePetPetGIF creates a 5-frame squishing animated headpet GIF from a user's avatar.
func (h *Handler) GeneratePetPetGIF(userID, avatarHash string) ([]byte, error) {
	const size = 128
	avImg, err := h.fetchImage(avatarURL(userID, avatarHash))
	if err != nil || avImg == nil {
		// Create a fallback placeholder avatar if unreachable
		fb := image.NewRGBA(image.Rect(0, 0, size, size))
		draw.Draw(fb, fb.Bounds(), &image.Uniform{color.RGBA{88, 101, 242, 255}}, image.Point{}, draw.Src)
		avImg = fb
	}

	squish := [][4]int{
		// dx, dy, w, h
		{14, 24, 98, 98},
		{10, 34, 106, 88},
		{6, 42, 114, 80},
		{10, 34, 106, 88},
		{14, 26, 98, 96},
	}

	anim := &gif.GIF{}
	for i, sq := range squish {
		frame := image.NewRGBA(image.Rect(0, 0, size, size))
		// Dark transparent-like background
		draw.Draw(frame, frame.Bounds(), &image.Uniform{color.RGBA{30, 31, 34, 255}}, image.Point{}, draw.Src)

		// Draw squished avatar
		dstRect := image.Rect(sq[0], sq[1], sq[0]+sq[2], sq[1]+sq[3])
		xdraw.BiLinear.Scale(frame, dstRect, avImg, avImg.Bounds(), draw.Over, nil)

		// Draw stylized patting hand on top (oscillates with frame)
		handY := 8 + int(math.Sin(float64(i)*math.Pi/2.5)*10)
		drawPetHand(frame, 26, handY)

		// Quantize to palette.Plan9
		palImg := image.NewPaletted(frame.Bounds(), palette.Plan9)
		draw.FloydSteinberg.Draw(palImg, frame.Bounds(), frame, image.Point{})
		anim.Image = append(anim.Image, palImg)
		anim.Delay = append(anim.Delay, 5) // 50ms per frame
	}

	var out bytes.Buffer
	if err := gif.EncodeAll(&out, anim); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func drawPetHand(img *image.RGBA, ox, oy int) {
	skin := color.RGBA{255, 220, 177, 255}
	outline := color.RGBA{180, 130, 90, 255}
	for y := 0; y < 34; y++ {
		for x := 0; x < 72; x++ {
			// Rounded palm + fingers silhouette
			nx := (float64(x) - 36) / 34.0
			ny := (float64(y) - 16) / 15.0
			d := nx*nx + ny*ny
			if d <= 1.0 {
				c := skin
				if d > 0.82 {
					c = outline
				}
				if ox+x < img.Bounds().Dx() && oy+y < img.Bounds().Dy() {
					img.SetRGBA(ox+x, oy+y, c)
				}
			}
		}
	}
}

func wrapText(s string, maxRunes int) []string {
	words := strings.Fields(s)
	var lines []string
	var cur string
	for _, w := range words {
		if len([]rune(cur))+len([]rune(w))+1 > maxRunes && cur != "" {
			lines = append(lines, cur)
			cur = w
		} else {
			if cur == "" {
				cur = w
			} else {
				cur += " " + w
			}
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

func loadSystemFont(size float64) font.Face {
	candidates := []string{
		`C:\Windows\Fonts\segoeui.ttf`,
		`C:\Windows\Fonts\arial.ttf`,
		`C:\Windows\Fonts\tahoma.ttf`,
	}
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		f, err := opentype.Parse(data)
		if err != nil {
			continue
		}
		face, err := opentype.NewFace(f, &opentype.FaceOptions{
			Size:    size,
			DPI:     72,
			Hinting: font.HintingFull,
		})
		if err == nil {
			return face
		}
	}
	return basicfont.Face7x13
}

func drawTextWithFace(dst *image.RGBA, x, y int, text string, col color.RGBA, face font.Face) {
	d := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(col),
		Face: face,
		Dot:  fixed.P(x, y),
	}
	d.DrawString(text)
}
