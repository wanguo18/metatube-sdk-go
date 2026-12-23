package javdb

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/PuerkitoBio/goquery"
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
}

func New() *JavDB {
	return &JavDB{
		Fetcher: fetch.Default(&fetch.Config{Referer: entryURL}),
		Scraper: scraper.NewDefaultScraper(
			Name, baseURL, Priority,
			language.Japanese,
			// JavDB 经常有 302/域名跳转，若需跟跳可移除 WithDisableRedirects()
			scraper.WithHeaders(map[string]string{
				"Referer": entryURL,
			}),
			scraper.WithCookies(baseURL, []*http.Cookie{
				{Name: "over18", Value: "1"},
			})),
	}
}

func (db *JavDB) NormalizeMovieID(id string) string {
	return strings.ToUpper(strings.TrimSpace(id))
}

func (db *JavDB) NormalizeMovieKeyword(keyword string) string {
	return strings.ToUpper(strings.TrimSpace(keyword))
}

func (db *JavDB) GetMovieInfoByID(id string) (info *model.MovieInfo, err error) {
	return db.GetMovieInfoByURL(fmt.Sprintf(movieURL, strings.TrimSpace(id)))
}

func (db *JavDB) ParseMovieIDFromURL(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	return db.NormalizeMovieID(path.Base(u.Path)), nil
}

func (db *JavDB) GetMovieInfoByURL(rawURL string) (info *model.MovieInfo, err error) {
	id, err := db.ParseMovieIDFromURL(rawURL)
	if err != nil {
		return
	}

	info = &model.MovieInfo{
		ID:            id,
		Provider:      db.Name(),
		Homepage:      rawURL,
		Actors:        []string{},
		PreviewImages: []string{},
		Genres:        []string{},
	}

	c := db.ClonedCollector()

	// 标题与封面：按实际抓到的 JavDB 详情页 DOM 调整
	c.OnXML(`//h2[contains(@class,"title")]/strong`, func(e *colly.XMLElement) {
		info.Title = strings.TrimSpace(e.Text)
	})
	c.OnXML(`//img[contains(@class,"video-cover")]`, func(e *colly.XMLElement) {
		info.CoverURL = e.Request.AbsoluteURL(e.Attr("src"))
		if info.ThumbURL == "" {
			info.ThumbURL = info.CoverURL
		}
	})

	// 面板字段（番号/日期/时长/片商/导演/系列/类别/演员）
	c.OnXML(`//div[contains(@class,"movie-panel-info")]/div[@class="panel-block"]`, func(e *colly.XMLElement) {
		label := strings.TrimSpace(e.ChildText(`.//strong`))
		val := strings.TrimSpace(e.ChildText(`.//span[@class="value"]`))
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
			e.DOM.Find("a").Each(func(_ int, s *goquery.Selection) {
				if g := strings.TrimSpace(s.Text()); g != "" {
					info.Genres = append(info.Genres, g)
				}
			})
		case strings.Contains(label, "演員") || strings.Contains(label, "出演"):
			e.DOM.Find("a").Each(func(_ int, s *goquery.Selection) {
				if a := strings.TrimSpace(s.Text()); a != "" {
					info.Actors = append(info.Actors, a)
				}
			})
		}
	})

	// 预览图
	c.OnXML(`//div[@class="preview-images"]/a`, func(e *colly.XMLElement) {
		if href := e.Request.AbsoluteURL(e.Attr("href")); href != "" {
			info.PreviewImages = append(info.PreviewImages, href)
		}
	})

	err = c.Visit(info.Homepage)
	return
}

func (db *JavDB) SearchMovie(keyword string) (results []*model.MovieSearchResult, err error) {
	c := db.ClonedCollector()

	c.OnXML(`//div[contains(@class,"movie-list")]/div[@class="item"]/a[@class="box"]`, func(e *colly.XMLElement) {
		homepage := e.Request.AbsoluteURL(e.Attr("href"))
		id, _ := db.ParseMovieIDFromURL(homepage)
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
	err = c.Visit(fmt.Sprintf(searchURL, q))
	return
}

func init() {
	provider.Register(Name, New)
}
