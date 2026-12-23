package javdb

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path"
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
		log.Printf("[JAVDB] try id=%s url=%s", cand, targetURL)
		info, err = db.GetMovieInfoByURL(targetURL)
		if err == nil && info != nil && strings.TrimSpace(info.Title) != "" {
			db.rememberIDCase(cand)
			return info, nil
		}
		if err != nil {
			lastErr = err
			log.Printf("[JAVDB] candidate failed cand=%s err=%v", cand, err)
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
		log.Printf("[JAVDB] request url=%s cookie=%q", r.URL.String(), r.Headers.Get("Cookie"))
	})

	c.OnResponse(func(r *colly.Response) {
		log.Printf("[JAVDB] response url=%s status=%d bytes=%d", r.Request.URL.String(), r.StatusCode, len(r.Body))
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

	// 标题与封面（优先 current-title，再回退 h2.title 去番号 / strong）
	var rawH2Title, strongText string
	c.OnHTML(`h2.title`, func(e *colly.HTMLElement) {
		rawH2Title = strings.TrimSpace(e.Text)
		strongText = strings.TrimSpace(e.ChildText(`strong`))
	})
	c.OnHTML(`h2.title > span.current-title`, func(e *colly.HTMLElement) {
		if t := strings.TrimSpace(e.Text); t != "" {
			info.Title = t
		}
	})
	c.OnHTML(`h2.title > strong`, func(e *colly.HTMLElement) {
		if info.Title == "" {
			if t := strings.TrimSpace(e.Text); t != "" {
				info.Title = t
			}
		}
	})
	c.OnHTML(`img.video-cover`, func(e *colly.HTMLElement) {
		info.CoverURL = e.Request.AbsoluteURL(e.Attr("src"))
		if info.ThumbURL == "" {
			info.ThumbURL = info.CoverURL
		}
	})

	// 面板字段（番号/日期/时长/片商/导演/系列/类别/演员）
	c.OnHTML(`div.movie-panel-info > div.panel-block`, func(e *colly.HTMLElement) {
		label := strings.TrimSpace(e.ChildText(`strong`))
		val := strings.TrimSpace(e.ChildText(`span.value`))
		switch {
		case strings.Contains(label, "番號") || strings.Contains(label, "品番"):
			info.Number = db.NormalizeMovieID(val)
		case strings.Contains(label, "日期") || strings.Contains(label, "発売日"):
			info.ReleaseDate = parser.ParseDate(val)
		case strings.Contains(label, "時長") || strings.Contains(label, "収録時間"):
			info.Runtime = parser.ParseRuntime(val)
		case strings.Contains(label, "片商") || strings.Contains(label, "メーカー"):
			info.Maker = val
		case strings.Contains(label, "導演") || strings.Contains(label, "監督"):
			info.Director = val
		case strings.Contains(label, "系列") || strings.Contains(label, "シリーズ"):
			info.Series = val
		case strings.Contains(label, "類別") || strings.Contains(label, "ジャンル"):
			e.ForEach(`a`, func(_ int, el *colly.HTMLElement) {
				if g := strings.TrimSpace(el.Text); g != "" {
					info.Genres = append(info.Genres, g)
				}
			})
		case strings.Contains(label, "演員") || strings.Contains(label, "出演"):
			e.ForEach(`a`, func(_ int, el *colly.HTMLElement) {
				if a := strings.TrimSpace(el.Text); a != "" {
					info.Actors = append(info.Actors, a)
				}
			})
		}
	})

	// 预览图
	c.OnHTML(`div.preview-images > a`, func(e *colly.HTMLElement) {
		if href := e.Request.AbsoluteURL(e.Attr("href")); href != "" {
			info.PreviewImages = append(info.PreviewImages, href)
		}
	})

	if err = c.Visit(info.Homepage); err != nil {
		log.Printf("[JAVDB] visit err url=%s err=%v", info.Homepage, err)
		return nil, err
	}
	if fetchErr != nil {
		return nil, fetchErr
	}

	if strings.TrimSpace(info.Title) == "" {
		t := strings.TrimSpace(strings.TrimPrefix(rawH2Title, strongText))
		if t == "" {
			t = strongText
		}
		info.Title = t
	}
	if strings.TrimSpace(info.Number) == "" && strongText != "" {
		info.Number = db.NormalizeMovieID(strongText)
	}

	log.Printf("[JAVDB] parsed id=%q number=%q title=%q date=%v cover=%q actors=%d",
		info.ID, info.Number, info.Title, info.ReleaseDate, info.CoverURL, len(info.Actors))

	if strings.TrimSpace(info.Title) == "" {
		log.Printf("[JAVDB] empty title url=%s cover=%q actors=%d", info.Homepage, info.CoverURL, len(info.Actors))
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
