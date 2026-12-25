package ingest

import (
	"encoding/xml"
	"net/mail"
	"strings"
	"time"
)

const (
	// rssNamespace is empty: the elements of RSS 2.0 have none, unlike those of its extensions.
	rssNamespace     = ""
	contentNamespace = "http://purl.org/rss/1.0/modules/content/"
)

type rssDocument struct {
	XMLName xml.Name  `xml:"rss"`
	Items   []rssItem `xml:"channel>item"`
}

// rssItem takes every element because a field tagged "link" would also take the atom:link that follows it.
type rssItem struct {
	Elements []rssElement `xml:",any"`
}

type rssElement struct {
	XMLName xml.Name
	Text    string `xml:",chardata"`
}

// parseRSS leaves out the cause because it can quote the text of the source.
func parseRSS(page []byte) ([]article, error) {
	var document rssDocument
	if err := xml.Unmarshal(page, &document); err != nil {
		return nil, ErrNotRSS
	}
	articles := make([]article, len(document.Items))
	for i, item := range document.Items {
		articles[i] = item.article()
	}
	return articles, nil
}

func (i rssItem) article() article {
	return article{
		url:         normalizeURL(i.text(rssNamespace, "link")),
		title:       strings.TrimSpace(i.text(rssNamespace, "title")),
		body:        plainText(i.text(contentNamespace, "encoded")),
		publishedAt: parseDate(i.text(rssNamespace, "pubDate")),
	}
}

func (i rssItem) text(namespace, name string) string {
	for _, element := range i.Elements {
		if element.XMLName == (xml.Name{Space: namespace, Local: name}) {
			return element.Text
		}
	}
	return ""
}

func parseDate(text string) time.Time {
	date, err := mail.ParseDate(strings.TrimSpace(text))
	if err != nil {
		return time.Time{}
	}
	return date
}
