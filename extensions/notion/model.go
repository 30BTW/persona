package main

import "encoding/json"

type notionPage struct {
	ID             string                     `json:"id"`
	Object         string                     `json:"object"`
	URL            string                     `json:"url"`
	LastEditedTime string                     `json:"last_edited_time"`
	Properties     map[string]json.RawMessage `json:"properties"`
}

type notionList[T any] struct {
	Results    []T     `json:"results"`
	HasMore    bool    `json:"has_more"`
	NextCursor *string `json:"next_cursor"`
}

type block struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	HasChildren bool       `json:"has_children"`
	Paragraph   richBlock  `json:"paragraph"`
	Heading1    richBlock  `json:"heading_1"`
	Heading2    richBlock  `json:"heading_2"`
	Heading3    richBlock  `json:"heading_3"`
	Bulleted    richBlock  `json:"bulleted_list_item"`
	Numbered    richBlock  `json:"numbered_list_item"`
	Todo        todoBlock  `json:"to_do"`
	Quote       richBlock  `json:"quote"`
	Callout     richBlock  `json:"callout"`
	Toggle      richBlock  `json:"toggle"`
	Code        richBlock  `json:"code"`
	ChildPage   childBlock `json:"child_page"`
	ChildDB     childBlock `json:"child_database"`
}

// childBlock is the body of a child_page or child_database block. Notion sends its title as a plain string, not as
// the rich text list every other block uses.
type childBlock struct {
	Title string `json:"title"`
}

type richBlock struct {
	RichText []richText `json:"rich_text"`
	Language string     `json:"language"`
}

type todoBlock struct {
	RichText []richText `json:"rich_text"`
	Checked  bool       `json:"checked"`
}

type richText struct {
	PlainText string `json:"plain_text"`
}
