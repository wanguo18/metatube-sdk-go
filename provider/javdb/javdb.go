package javdb

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/gocolly/colly/v2"
	"golang.org/x/text/language"

	"github.com/metatube-community/metatube-sdk-go/common/fetch"
	"github.com/metatube-community/metatube-sdk-go/common/parser"
	"github.com/metatube-community/metatube-sdk-go/model"
	"github.com/metatube-community/metatube-sdk-go/provider"
	"github.com/metatube-community/metatube-sdk-go/provider/internal/scraper"
)

var (
	_ provider.MovieProvider = (*JavDB)(nil)
	_ provider.MovieSearcher = (*JavDB)(nil)
	_ provider.Fetcher       = (*JavDB)(nil)
)

const (
	Name     = "JavDB"
	Priority = 1000 - 6
)

const (
	baseURL   = "https://javdb.com/"
	entryURL  = "https://javdb.com/zenzen"
	movieURL  = "https://javdb.com/v/%s"
	searchURL = "https://javdb.com/search?q=%s&f=all"
)

var numberPrefixRe = regexp.MustCompile(`^[A-Za-z]{2,10}[-_ ]?\d+`)

type JavDB struct {
	*fetch.Fetcher
	*scraper.Scraper

	mu        sync.RWMutex
	idCaseMap map[string]string
}

func New() *JavDB {
	return &JavDB{
		Fetcher: fetch.Default(&fetch.Config{Referer: entryURL}),
		Scraper: scraper.NewDefaultScraper(
			Name, baseURL, Priority,
			language.Japanese,
			scraper.WithHeaders(map[string]string{
				"Referer": entryURL,
			}),
			scraper.WithCookies(baseURL, []*http.Cookie{
				{Name: "over18", Value: "1"},
			}),
		),
		idCaseMap: make(map[string]string),
	}
}

func (db *JavDB) rememberIDCase(rawID string) {
	rawID = strings.TrimSpace(rawID)
	if rawID == "" {
		return
	}
	db.mu.Lock()
	db.idCaseMap[strings.ToUpper(rawID)] = rawID
	db.mu.Unlock()
}

func (db *JavDB) lookupIDCase(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	db.mu.RLock()
	mapped, ok := db.idCaseMap[strings.ToUpper(id)]
	db.mu.RUnlock()
	if ok && mapped != "" {
		return mapped
	}
	return id
}

func (db *JavDB) NormalizeMovieID(id string) string {
	return strings.ToUpper(strings.TrimSpace(id))
}

func (db *JavDB) NormalizeMovieKeyword(keyword string) string {
	return strings.ToUpper(strings.TrimSpace(keyword))
}

func (db *JavDB) ParseMovieIDFromURL(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(path.Base(u.Path)), nil
}

func splitNumberAndTitle(raw string) (number, title string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	if m := numberPrefixRe.FindString(raw); m != "" {
		number = strings.ToUpper(strings.TrimSpace(m))
		title = strings.TrimSpace(strings.TrimPrefix(raw, m))
		return number, title
	}
	parts := strings.SplitN(raw, " ", 2)
	if len(parts) == 2 {
		return strings.ToUpper(strings.TrimSpace(parts[0])), strings.TrimSpace(parts[1])
	}
	return "", raw
}

func isValidPreviewURL(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	p := strings.ToLower(u.Path)
	if strings.Contains(p, "/login") || strings.Contains(p, "/signup") {
		return false
	}
	return strings.HasSuffix(p, ".jpg") || strings.HasSuffix(p, ".jpeg") || strings.HasSuffix(p, ".png") || strings.HasSuffix(p, ".webp")
}

func (db *JavDB) GetMovieInfoByID(id string) (info *model.MovieInfo, err error) {
	id = strings.TrimSpace(id)
	mapped := db.lookupIDCase(id)

	candidates := make([]string, 0, 4)
	appendUnique := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		for _, existing := range candidates {
			if existing == v {
				return
			}
		}
		candidates = append(candidates, v)
	}

	appendUnique(mapped)
	appendUnique(id)
	appendUnique(strings.ToLower(id))
	appendUnique(strings.ToUpper(id))

	var lastErr error
	for _, cand := range candidates {
		targetURL := fmt.Sprintf(movieURL, cand)
		info, err = db.GetMovieInfoByURL(targetURL)
		if err == nil && info != nil && strings.TrimSpace(info.Title) != "" {
			db.rememberIDCase(cand)
			return info, nil
		}
		if err != nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return info, err
}

func (db *JavDB) GetMovieInfoByURL(rawURL string) (info *model.MovieInfo, err error) {
	id, err := db.ParseMovieIDFromURL(rawURL)
	if err != nil {
		return nil, err
	}
	db.rememberIDCase(id)

	info = &model.MovieInfo{
		ID:            id,
		Provider:      db.Name(),
		Homepage:      rawURL,
		Actors:        []string{},
		PreviewImages: []string{},
		Genres:        []string{},
	}

	c := db.ClonedCollector()

	c.OnRequest(func(r *colly.Request) {
		if r.Headers.Get("Cookie") == "" {
			r.Headers.Set("Cookie", "over18=1")
		}
		if r.Headers.Get("Referer") == "" {
			r.Headers.Set("Referer", entryURL)
		}
	})

	var fetchErr error
	c.OnError(func(r *colly.Response, e error) {
		status := 0
		reqURL := rawURL
		if r != nil {
			status = r.StatusCode
			if r.Request != nil && r.Request.URL != nil {
				reqURL = r.Request.URL.String()
			}
		}
		fetchErr = fmt.Errorf("javdb fetch failed url=%s status=%d: %w", reqURL, status, e)
		log.Printf("[JAVDB] %v", fetchErr)
	})

	var strongRaw, currentTitle, originTitle string
	c.OnHTML(`h2.title strong`, func(e *colly.HTMLElement) {
		if strongRaw == "" {
			strongRaw = strings.TrimSpace(e.Text)
		}
	})
	c.OnHTML(`h2.title .current-title`, func(e *colly.HTMLElement) {
		if t := strings.TrimSpace(e.Text); t != "" {
			currentTitle = t
		}
	})
	c.OnHTML(`h2.title .origin-title`, func(e *colly.HTMLElement) {
		if t := strings.TrimSpace(e.Text); t != "" {
			originTitle = t
		}
	})

	c.OnHTML(`img.video-cover`, func(e *colly.HTMLElement) {
		src := e.Request.AbsoluteURL(e.Attr("src"))
		if isValidPreviewURL(src) {
			info.CoverURL = src
			if info.ThumbURL == "" {
				info.ThumbURL = src
			}
		}
	})

	c.OnHTML(`div.movie-panel-info .panel-block`, func(e *colly.HTMLElement) {
		label := strings.TrimSpace(e.ChildText(`strong`))
		val := strings.TrimSpace(e.ChildText(`.value`))
		if val == "" {
			// 兜底：去掉 label 文本后的剩余内容
			full := strings.TrimSpace(e.Text)
			val = strings.TrimSpace(strings.TrimPrefix(full, label))
		}

		links := make([]string, 0)
		e.ForEach(`a`, func(_ int, el *colly.HTMLElement) {
			txt := strings.TrimSpace(el.Text)
			if txt != "" && !strings.Contains(txt, "复制") && !strings.Contains(strings.ToLower(txt), "copy") {
				links = append(links, txt)
			}
		})

		switch {
		case strings.Contains(label, "番號") || strings.Contains(label, "品番"):
			if num, _ := splitNumberAndTitle(val); num != "" {
				info.Number = num
			} else if val != "" {
				info.Number = db.NormalizeMovieID(val)
			}
		case strings.Contains(label, "日期") || strings.Contains(label, "発売日"):
			info.ReleaseDate = parser.ParseDate(val)
		case strings.Contains(label, "時長") || strings.Contains(label, "収録時間"):
			info.Runtime = parser.ParseRuntime(val)
		case strings.Contains(label, "片商") || strings.Contains(label, "メーカー"):
			if len(links) > 0 {
				info.Maker = links[0]
			} else {
				info.Maker = val
			}
		case strings.Contains(label, "發行") || strings.Contains(label, "レーベル"):
			if len(links) > 0 {
				info.Label = links[0]
			} else {
				info.Label = val
			}
		case strings.Contains(label, "導演") || strings.Contains(label, "監督"):
			if len(links) > 0 {
				info.Director = links[0]
			} else {
				info.Director = val
			}
		case strings.Contains(label, "系列") || strings.Contains(label, "シリーズ"):
			if len(links) > 0 {
				info.Series = links[0]
			} else {
				info.Series = val
			}
		case strings.Contains(label, "類別") || strings.Contains(label, "ジャンル"):
			if len(links) > 0 {
				info.Genres = append(info.Genres, links...)
			}
		case strings.Contains(label, "演員") || strings.Contains(label, "出演"):
			if len(links) > 0 {
				info.Actors = append(info.Actors, links...)
			}
		}
	})

	seenPreview := make(map[string]struct{})
	addPreview := func(raw string) {
		if !isValidPreviewURL(raw) {
			return
		}
		if _, ok := seenPreview[raw]; ok {
			return
		}
		seenPreview[raw] = struct{}{}
		info.PreviewImages = append(info.PreviewImages, raw)
	}

	c.OnHTML(`div.preview-images a[href], div.preview-images img[data-src], div.preview-images img[src]`, func(e *colly.HTMLElement) {
		for _, attr := range []string{"href", "data-src", "src"} {
			if v := strings.TrimSpace(e.Attr(attr)); v != "" {
				addPreview(e.Request.AbsoluteURL(v))
			}
		}
	})

	if err = c.Visit(info.Homepage); err != nil {
		return nil, err
	}
	if fetchErr != nil {
		return nil, fetchErr
	}

	parsedNum, parsedTitle := splitNumberAndTitle(strongRaw)
	if info.Number == "" && parsedNum != "" {
		info.Number = parsedNum
	}

	switch {
	case currentTitle != "":
		info.Title = currentTitle
	case parsedTitle != "":
		info.Title = parsedTitle
	case originTitle != "":
		info.Title = originTitle
	default:
		info.Title = strongRaw
	}

	if strings.TrimSpace(info.Title) == "" {
		return nil, fmt.Errorf("javdb empty title for %s", info.Homepage)
	}
	return info, nil
}

func (db *JavDB) SearchMovie(keyword string) (results []*model.MovieSearchResult, err error) {
	c := db.ClonedCollector()

	c.OnXML(`//div[contains(@class,"movie-list")]/div[@class="item"]/a[@class="box"]`, func(e *colly.XMLElement) {
		homepage := e.Request.AbsoluteURL(e.Attr("href"))
		id, _ := db.ParseMovieIDFromURL(homepage)
		db.rememberIDCase(id)
		thumb := e.Request.AbsoluteURL(e.ChildAttr(`.//div[contains(@class,"cover")]/img`, "src"))
		numberText := strings.TrimSpace(e.ChildText(`.//div[@class="video-title"]/strong`))
		titleText := strings.TrimSpace(e.ChildText(`.//div[@class="video-title"]`))
		titleText = strings.TrimSpace(strings.TrimPrefix(titleText, numberText))

		results = append(results, &model.MovieSearchResult{
			ID:          id,
			Number:      db.NormalizeMovieID(numberText),
			Title:       titleText,
			Provider:    db.Name(),
			Homepage:    homepage,
			ThumbURL:    thumb,
			CoverURL:    thumb,
			ReleaseDate: parser.ParseDate(e.ChildText(`.//div[@class="meta"]`)),
		})
	})

	q := url.QueryEscape(strings.TrimSpace(keyword))
	if err = c.Visit(fmt.Sprintf(searchURL, q)); err != nil {
		return nil, err
	}
	return results, nil
}

func init() {
	provider.Register(Name, New)
}
