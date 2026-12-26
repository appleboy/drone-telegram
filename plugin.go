package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tgbotapi "github.com/OvyFlash/telegram-bot-api"
	"github.com/appleboy/drone-template-lib/template"
)

const (
	formatMarkdown = "Markdown"
	formatHTML     = "HTML"
)

type (
	// GitHub information.
	GitHub struct {
		Workflow  string
		Workspace string
		Action    string
		EventName string
		EventPath string
	}

	// Repo information.
	Repo struct {
		FullName  string
		Namespace string
		Name      string
	}

	// Commit information.
	Commit struct {
		Sha     string
		Ref     string
		Branch  string
		Link    string
		Author  string
		Avatar  string
		Email   string
		Message string
	}

	// Build information.
	Build struct {
		Tag      string
		Event    string
		Number   int
		Status   string
		Link     string
		Started  int64
		Finished int64
		PR       string
		DeployTo string
	}

	// Config for the plugin.
	Config struct {
		Token            string
		Debug            bool
		MatchEmail       bool
		To               []string
		MessageThreadID  int
		Message          string
		MessageFile      string
		RichMessageFile  string
		WidgetFile       string
		TemplateVarsFile string
		TemplateVars     string
		Photo            []string
		Document         []string
		Sticker          []string
		Audio            []string
		Voice            []string
		Location         []string
		Video            []string
		Venue            []string
		Format           string
		GitHub           bool
		Socks5           string

		DisableWebPagePreview bool
		DisableNotification   bool
	}

	// Plugin values.
	Plugin struct {
		GitHub GitHub
		Repo   Repo
		Commit Commit
		Build  Build
		Config Config
		Tpl    map[string]string
	}

	// Location format
	Location struct {
		Title     string
		Address   string
		Latitude  float64
		Longitude float64
	}
)

var icons = map[string]string{
	"failure":   "❌",
	"cancelled": "❕",
	"success":   "✅",
}

func trimElement(keys []string) []string {
	newKeys := make([]string, 0, len(keys))

	for _, value := range keys {
		value = strings.TrimSpace(value)
		if len(value) == 0 {
			continue
		}
		newKeys = append(newKeys, value)
	}

	return newKeys
}

func escapeMarkdown(keys []string) []string {
	newKeys := make([]string, 0, len(keys))

	for _, value := range keys {
		value = escapeMarkdownOne(value)
		if len(value) == 0 {
			continue
		}
		newKeys = append(newKeys, value)
	}

	return newKeys
}

func escapeMarkdownOne(str string) string {
	ends := markdownDelimiters(str)
	var out strings.Builder
	out.Grow(len(str))
	for i := 0; i < len(str); {
		end := 0
		switch str[i] {
		case '`':
			end = ends[i]
		case '[':
			if labelEnd := ends[i]; labelEnd > 0 && labelEnd < len(str) && str[labelEnd] == '(' {
				end = ends[labelEnd]
			}
		case 'h':
			if strings.HasPrefix(str[i:], "https://") || strings.HasPrefix(str[i:], "http://") {
				end = markdownURLEnd(str, i)
			}
		}
		if end > i {
			out.WriteString(str[i:end])
			i = end
			continue
		}
		// Preserve escaped delimiters, including the backslash parity that
		// determines whether a following delimiter can open an entity.
		if str[i] == '\\' && i+1 < len(str) {
			out.WriteString(str[i : i+2])
			i += 2
			continue
		}
		if str[i] == '_' && (i == 0 || str[i-1] != '\\') {
			out.WriteByte('\\')
		}
		out.WriteByte(str[i])
		i++
	}
	return out.String()
}

// markdownDelimiters indexes complete delimiters before scanning the message.
// This keeps repeated unmatched brackets/backticks from rescanning the tail.
// Values are exclusive ends; backticks point to the next run of the same size.
func markdownDelimiters(str string) map[int]int {
	ends := make(map[int]int)
	var brackets, parens []int
	lastTick := [4]int{-1, -1, -1, -1}
	for i := 0; i < len(str); i++ {
		switch str[i] {
		case '\\':
			i++
		case '`':
			start := i
			for i+1 < len(str) && str[i+1] == '`' {
				i++
			}
			size := i - start + 1
			if size == 1 || size == 3 {
				if previous := lastTick[size]; previous >= 0 {
					ends[previous] = i + 1
				}
				lastTick[size] = start
			}
		case '[':
			brackets = append(brackets, i)
		case ']':
			if len(brackets) > 0 {
				ends[brackets[len(brackets)-1]] = i + 1
				brackets = brackets[:len(brackets)-1]
			}
		case '(':
			parens = append(parens, i)
		case ')':
			if len(parens) > 0 {
				ends[parens[len(parens)-1]] = i + 1
				parens = parens[:len(parens)-1]
			}
		}
	}
	return ends
}

// markdownURLEnd preserves bare HTTP(S) URLs, including balanced parentheses,
// without consuming surrounding code/link delimiters or text after whitespace.
func markdownURLEnd(str string, start int) int {
	if start > 0 {
		previous, _ := utf8.DecodeLastRuneInString(str[:start])
		if unicode.IsLetter(previous) || unicode.IsDigit(previous) ||
			strings.ContainsRune("_/\\", previous) {
			return 0
		}
	}
	depth := 0
	i := start
	for i < len(str) {
		r, size := utf8.DecodeRuneInString(str[i:])
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("`<>[]", r) {
			break
		}
		if r == '(' {
			depth++
		} else if r == ')' {
			if depth == 0 {
				break
			}
			depth--
		}
		i += size
	}
	return i
}

// renderMessages escapes the final Markdown context rather than mutating
// template fields, which can occur in both ordinary text and code or links.
func (p *Plugin) renderMessages(messages []string) ([]string, error) {
	var rendered []string
	for _, value := range trimElement(messages) {
		txt, err := template.RenderTrim(value, p)
		if err != nil {
			return nil, err
		}
		txt = html.UnescapeString(txt)
		if p.Config.Format == formatMarkdown {
			txt = escapeMarkdownOne(txt)
		}
		rendered = append(rendered, txt)
	}
	return rendered, nil
}

func globList(keys []string) []string {
	newKeys := make([]string, 0, len(keys))

	for _, pattern := range keys {
		pattern = strings.TrimSpace(pattern)
		matches, err := filepath.Glob(pattern)
		if err != nil {
			log.Printf("Glob error for %q: %s", pattern, err)
			continue
		}
		newKeys = append(newKeys, matches...)
	}

	return newKeys
}

func convertLocation(value string) (Location, bool) {
	var latitude, longitude float64
	var title, address string
	var err error
	values := trimElement(strings.Split(value, " "))

	if len(values) < 2 {
		return Location{}, true
	}

	if len(values) > 2 {
		title = values[2]
	}

	if len(values) > 3 {
		address = values[3]
	}

	latitude, err = strconv.ParseFloat(values[0], 64)
	if err != nil {
		log.Println(err.Error())
		return Location{}, true
	}

	longitude, err = strconv.ParseFloat(values[1], 64)
	if err != nil {
		log.Println(err.Error())
		return Location{}, true
	}

	return Location{
		Title:     title,
		Address:   address,
		Latitude:  latitude,
		Longitude: longitude,
	}, false
}

func loadTextFromFile(filename string) ([]string, error) {
	content, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	return []string{string(content)}, nil
}

func parseTo(to []string, authorEmail string, matchEmail bool) []int64 {
	var emails []int64
	var ids []int64
	attachEmail := true

	for _, value := range trimElement(to) {
		idArray := trimElement(strings.Split(value, ":"))

		// check id
		id, err := strconv.ParseInt(idArray[0], 10, 64)
		if err != nil {
			continue
		}

		// check match author email
		if len(idArray) > 1 {
			if email := idArray[1]; email != authorEmail {
				continue
			}

			emails = append(emails, id)
			attachEmail = false
			continue
		}

		ids = append(ids, id)
	}

	if matchEmail && !attachEmail {
		return emails
	}

	ids = append(ids, emails...)

	return ids
}

// Exec executes the plugin.
func (p *Plugin) Exec() (err error) {
	if len(p.Config.Token) == 0 || len(p.Config.To) == 0 {
		return errors.New("missing telegram token or user list")
	}

	var widget tgbotapi.Params
	if p.Config.WidgetFile != "" {
		widget, err = p.prepareWidget()
		if err != nil {
			return err
		}
	}

	var richMessage *tgbotapi.InputRichMessage
	if p.Config.RichMessageFile != "" {
		if p.Config.Message != "" || p.Config.MessageFile != "" {
			return errors.New("rich_message_file cannot be combined with message or message_file")
		}
		richMessage, err = loadRichMessage(p.Config.RichMessageFile)
		if err != nil {
			return err
		}
	}

	var message []string
	switch {
	case richMessage != nil || widget != nil:
		// Structured messages are caller-rendered; do not process them as templates.
	case len(p.Config.MessageFile) > 0:
		message, err = loadTextFromFile(p.Config.MessageFile)
		if err != nil {
			return fmt.Errorf("error loading message file '%s': %w", p.Config.MessageFile, err)
		}
	case len(p.Config.Message) > 0:
		message = []string{p.Config.Message}
	default:
		p.Config.Format = formatMarkdown
		message = p.Message()
	}

	if p.Config.TemplateVars != "" {
		p.Tpl = make(map[string]string)
		if err = json.Unmarshal([]byte(p.Config.TemplateVars), &p.Tpl); err != nil {
			return fmt.Errorf(
				"unable to unmarshal template vars from JSON string '%s': %w",
				p.Config.TemplateVars,
				err,
			)
		}
	}

	if p.Config.TemplateVarsFile != "" {
		content, err := os.ReadFile(p.Config.TemplateVarsFile)
		if err != nil {
			return fmt.Errorf(
				"unable to read file with template vars '%s': %w",
				p.Config.TemplateVarsFile,
				err,
			)
		}
		vars := make(map[string]string)
		if err = json.Unmarshal(content, &vars); err != nil {
			return fmt.Errorf(
				"unable to unmarshal template vars from JSON file '%s': %w",
				p.Config.TemplateVarsFile,
				err,
			)
		}
		// File variables take precedence over inline variables
		if p.Tpl == nil {
			p.Tpl = vars
		} else {
			maps.Copy(p.Tpl, vars)
		}
	}

	var opts []tgbotapi.BotAPIOption
	var client *http.Client
	if widget != nil {
		client = &http.Client{
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if len(p.Config.Socks5) > 0 {
		var proxyURL *url.URL
		proxyURL, err = url.Parse(p.Config.Socks5)
		if err != nil {
			if widget != nil {
				return errors.New("invalid widget proxy URL")
			}
			return fmt.Errorf("unable to parse socks5 proxy URL '%s': %w", p.Config.Socks5, err)
		}
		if client == nil {
			client = &http.Client{}
		}
		client.Transport = &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	}

	if client != nil {
		opts = append(opts, tgbotapi.WithHTTPClient(client))
	}
	bot, err := tgbotapi.NewBotAPIWithOptions(p.Config.Token, opts...)
	if err != nil {
		if widget != nil {
			return errors.New("unable to initialize widget bot client")
		}
		return err
	}

	bot.Debug = p.Config.Debug && widget == nil

	ids := parseTo(p.Config.To, p.Commit.Email, p.Config.MatchEmail)
	photos := globList(p.Config.Photo)
	documents := globList(p.Config.Document)
	stickers := globList(p.Config.Sticker)
	audios := globList(p.Config.Audio)
	voices := globList(p.Config.Voice)
	videos := globList(p.Config.Video)
	locations := trimElement(p.Config.Location)
	venues := trimElement(p.Config.Venue)

	// pre-render message templates (identical for all users)
	renderedMessages, err := p.renderMessages(message)
	if err != nil {
		return err
	}

	// pre-parse locations and venues (identical for all users)
	var parsedLocations []Location
	for _, value := range locations {
		loc, empty := convertLocation(value)
		if !empty {
			parsedLocations = append(parsedLocations, loc)
		}
	}

	var parsedVenues []Location
	for _, value := range venues {
		loc, empty := convertLocation(value)
		if !empty {
			parsedVenues = append(parsedVenues, loc)
		}
	}

	for _, user := range ids {
		if widget != nil {
			return p.sendWidget(bot, widget, user)
		}
		if richMessage != nil {
			msg := tgbotapi.NewSendRichMessage(user, *richMessage)
			msg.MessageThreadID = p.Config.MessageThreadID
			msg.DisableNotification = p.Config.DisableNotification
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}
		for _, txt := range renderedMessages {
			msg := tgbotapi.NewMessage(user, txt)
			msg.MessageThreadID = p.Config.MessageThreadID
			msg.ParseMode = p.Config.Format
			msg.LinkPreviewOptions.IsDisabled = p.Config.DisableWebPagePreview
			msg.DisableNotification = p.Config.DisableNotification
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}

		for _, value := range photos {
			msg := tgbotapi.NewPhoto(user, tgbotapi.FilePath(value))
			msg.MessageThreadID = p.Config.MessageThreadID
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}

		for _, value := range documents {
			msg := tgbotapi.NewDocument(user, tgbotapi.FilePath(value))
			msg.MessageThreadID = p.Config.MessageThreadID
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}

		for _, value := range stickers {
			msg := tgbotapi.NewSticker(user, tgbotapi.FilePath(value))
			msg.MessageThreadID = p.Config.MessageThreadID
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}

		for _, value := range audios {
			msg := tgbotapi.NewAudio(user, tgbotapi.FilePath(value))
			msg.MessageThreadID = p.Config.MessageThreadID
			msg.Title = "Audio Message"
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}

		for _, value := range voices {
			msg := tgbotapi.NewVoice(user, tgbotapi.FilePath(value))
			msg.MessageThreadID = p.Config.MessageThreadID
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}

		for _, value := range videos {
			msg := tgbotapi.NewVideo(user, tgbotapi.FilePath(value))
			msg.MessageThreadID = p.Config.MessageThreadID
			msg.Caption = "Video Message"
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}

		for _, loc := range parsedLocations {
			msg := tgbotapi.NewLocation(user, loc.Latitude, loc.Longitude)
			msg.MessageThreadID = p.Config.MessageThreadID
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}

		for _, loc := range parsedVenues {
			msg := tgbotapi.NewVenue(
				user,
				loc.Title,
				loc.Address,
				loc.Latitude,
				loc.Longitude,
			)
			msg.MessageThreadID = p.Config.MessageThreadID
			if err := p.Send(bot, msg); err != nil {
				return err
			}
		}
	}

	return nil
}

// Send bot message.
func (p *Plugin) Send(bot *tgbotapi.BotAPI, msg tgbotapi.Chattable) error {
	message, err := bot.Send(msg)

	if p.Config.Debug {
		log.Println("=====================")
		log.Printf("Response Message: %#v\n", message)
		log.Println("=====================")
	}

	if err == nil {
		return nil
	}

	return errors.New(strings.ReplaceAll(err.Error(), p.Config.Token, "<token>"))
}

// Message is plugin default message.
func (p *Plugin) Message() []string {
	icon := icons[strings.ToLower(p.Build.Status)]

	if p.Config.GitHub {
		return []string{fmt.Sprintf("%s/%s triggered by %s (%s)",
			p.Repo.FullName,
			p.GitHub.Workflow,
			p.Repo.Namespace,
			p.GitHub.EventName,
		)}
	}

	// ✅  Build #106 of drone-telegram succeeded.
	//
	// 📝 Commit by appleboy on master:
	//  chore: update default template
	//
	// 🌐 https://cloud.drone.io/appleboy/drone-telegram/106
	return []string{
		fmt.Sprintf("%s Build #%d of `%s` %s.\n\n📝 Commit by %s on `%s`:\n``` %s ```\n\n🌐 %s",
			icon,
			p.Build.Number,
			p.Repo.FullName,
			p.Build.Status,
			p.Commit.Author,
			p.Commit.Branch,
			p.Commit.Message,
			p.Build.Link,
		),
	}
}
