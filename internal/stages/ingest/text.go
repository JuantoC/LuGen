package ingest

import (
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const blockSeparator = "\n\n"

// plainText uses the tokenizer because html.Parse rejects more than 512 nested elements.
func plainText(markup string) string {
	tokenizer := html.NewTokenizer(strings.NewReader(markup))
	var text textBlocks
	for kind := tokenizer.Next(); kind != html.ErrorToken; kind = tokenizer.Next() {
		switch kind {
		case html.TextToken:
			text.write(tokenizer.Text())
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			text.passTag(tokenizer, kind)
		}
	}
	text.closeBlock()
	return strings.Join(text.blocks, blockSeparator)
}

type textBlocks struct {
	blocks []string
	open   strings.Builder
	// hiddenDepth counts the open elements whose text is not part of the article.
	hiddenDepth int
}

func (t *textBlocks) write(text []byte) {
	if t.hiddenDepth == 0 {
		t.open.Write(text)
	}
}

func (t *textBlocks) passTag(tokenizer *html.Tokenizer, kind html.TokenType) {
	name, _ := tokenizer.TagName()
	tag := atom.Lookup(name)
	if tag != atom.Script && tag != atom.Style {
		// Without this, the markup inside an iframe or a noscript comes as text.
		tokenizer.NextIsNotRawText()
	}
	if hidesText(tag) {
		t.hide(kind)
	}
	if separatesText(tag) {
		t.closeBlock()
	}
}

func (t *textBlocks) hide(kind html.TokenType) {
	if kind == html.EndTagToken {
		t.hiddenDepth = max(0, t.hiddenDepth-1)
		return
	}
	t.hiddenDepth++
}

func (t *textBlocks) closeBlock() {
	if words := strings.Fields(t.open.String()); len(words) > 0 {
		t.blocks = append(t.blocks, strings.Join(words, " "))
	}
	t.open.Reset()
}

// hidesText covers nav and button because the feed of NASA brings the menu of the site inside some articles.
func hidesText(tag atom.Atom) bool {
	switch tag {
	case atom.Script, atom.Style, atom.Nav, atom.Button:
		return true
	}
	return false
}

func separatesText(tag atom.Atom) bool {
	switch tag {
	case atom.P, atom.Div, atom.Section, atom.Blockquote, atom.Pre, atom.Br,
		atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6,
		atom.Li, atom.Dt, atom.Dd, atom.Tr, atom.Th, atom.Td, atom.Figcaption, atom.Nav, atom.Button:
		return true
	}
	return false
}
