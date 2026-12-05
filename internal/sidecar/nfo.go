package sidecar

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"vfast/internal/model"
)

// ParseNFO 解析 Jellyfin 变体的 movie.nfo。
//
// 解析是字段级的容错：未知的顶层元素原样收进 Extra，已知元素出现
// 类型不符（例如 year 不是整数）时跳过该字段。只有 XML 本身结构性
// 错误才会返回 error。
func ParseNFO(data []byte) (*Metadata, error) {
	// 有些工具写出的 NFO 带 UTF-8 BOM；XML 声明前出现它会破坏结构解析。
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	dec := xml.NewDecoder(bytes.NewReader(data))
	// NFO 正文里常出现 &nbsp; 一类的 HTML 实体，按 HTML 实体表解析
	// 可以减少无谓失败，同时不放松标签配对等结构校验。
	dec.Entity = xml.HTMLEntity

	m := &Metadata{Source: SourceNFO}
	foundRoot := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nfoError(err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if foundRoot {
				return nil, fmt.Errorf("解析 NFO: 存在多个根元素")
			}
			foundRoot = true
			m.ItemType = tvItemType(t.Name.Local)
			if err := parseMovieChildren(dec, data, m); err != nil {
				return nil, nfoError(err)
			}
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return nil, fmt.Errorf("解析 NFO: 根元素之外出现文本")
			}
		}
	}
	if !foundRoot {
		return nil, errors.New("解析 NFO: 找不到根元素")
	}
	if err := m.Normalize(); err != nil {
		return nil, err
	}
	return m, nil
}

// parseMovieChildren 读取根元素的所有子元素，直到根元素结束。
//
// start 是元素起始位置，data 保留原始字节，用于把未知元素按原样
// 截取到 Extra。已知元素的名称按小写匹配，以容忍大小写差异。
func parseMovieChildren(dec *xml.Decoder, data []byte, m *Metadata) error {
	for {
		start := dec.InputOffset()
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if m.ItemType != model.TypeSeason && m.ItemType != model.TypeEpisode {
				switch name {
				case "season", "seasonnumber", "episode":
					name = ""
				}
			}
			if name == "aired" && m.ItemType != model.TypeEpisode {
				name = ""
			}
			switch name {
			case "season", "seasonnumber", "episode":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				if value, err := strconv.Atoi(strings.TrimSpace(text)); err == nil && value >= 0 {
					if name == "episode" {
						m.EpisodeNumber = &value
					} else {
						m.SeasonNumber = &value
					}
				}
			case "title":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.Title = text
			case "originaltitle":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.OriginalTitle = text
			case "sorttitle":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.SortTitle = text
			case "plot":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.Overview = text
			case "outline":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				if strings.TrimSpace(m.Overview) == "" {
					m.Overview = text
				}
			case "year":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				if value, ok := parseIntPrefix(text); ok {
					m.Year = value
				}
			case "premiered", "aired":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.Premiered = text
			case "rating":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				if value, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
					m.Rating = value
				}
			case "officialrating":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.OfficialRating = text
			case "runtime":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				if value, ok := parseIntPrefix(text); ok {
					m.RuntimeMinutes = value
				}
			case "tagline":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.Tagline = text
			case "format":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.Format = text
			case "dateadded":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.DateAdded = text
			case "datemodified":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.DateModified = text
			case "studio":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.Studio = text
			case "genre":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.Genres = append(m.Genres, text)
			case "tag":
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				m.Tags = append(m.Tags, text)
			case "uniqueid":
				idType := ""
				for _, attr := range t.Attr {
					if strings.EqualFold(attr.Name.Local, "type") {
						idType = strings.TrimSpace(attr.Value)
						break
					}
				}
				text, err := readElementText(dec)
				if err != nil {
					return err
				}
				if m.UniqueIDs == nil {
					m.UniqueIDs = make(map[string]string)
				}
				m.UniqueIDs[idType] = strings.TrimSpace(text)
			case "actor":
				person, err := parsePerson(dec)
				if err != nil {
					return err
				}
				m.Actor = append(m.Actor, person)
			case "director":
				person, err := parsePerson(dec)
				if err != nil {
					return err
				}
				m.Director = append(m.Director, person)
			case "writer":
				person, err := parsePerson(dec)
				if err != nil {
					return err
				}
				m.Writer = append(m.Writer, person)
			default:
				if err := skipElement(dec); err != nil {
					return err
				}
				raw := strings.TrimSpace(string(data[start:dec.InputOffset()]))
				if raw != "" {
					m.Extra = append(m.Extra, raw)
				}
			}
		case xml.EndElement:
			return nil
		}
	}
}

// readElementText 消费一个元素直到它的结束标签，并返回其内部的全部字符数据。
//
// 已知元素里如果误嵌套了别的标签，这里会把其中文本拼起来；数值字段
// 随后解析失败时自然被忽略，不需要额外区分错误类型。
func readElementText(dec *xml.Decoder) (string, error) {
	var b strings.Builder
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			b.Write(t)
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return b.String(), nil
}

// parsePerson 解析演员或导演/编剧元素。
//
// Jellyfin 的 actor 使用嵌套字段，导演与编剧则常写成纯文本；两种形态
// 都在这里兼容。未知子元素会被跳过，不影响整份文件的解析。
func parsePerson(dec *xml.Decoder) (PersonRef, error) {
	var person PersonRef
	for {
		tok, err := dec.Token()
		if err != nil {
			return person, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch strings.ToLower(t.Name.Local) {
			case "name", "person":
				text, err := readElementText(dec)
				if err != nil {
					return person, err
				}
				if person.Name == "" {
					person.Name = strings.TrimSpace(text)
				}
			case "role":
				text, err := readElementText(dec)
				if err != nil {
					return person, err
				}
				person.Role = text
			case "thumb":
				text, err := readElementText(dec)
				if err != nil {
					return person, err
				}
				person.Thumb = text
			case "order", "sortorder":
				text, err := readElementText(dec)
				if err != nil {
					return person, err
				}
				if value, ok := parseIntPrefix(text); ok {
					person.Order = value
				}
			default:
				if err := skipElement(dec); err != nil {
					return person, err
				}
			}
		case xml.CharData:
			// 兼容 <director>姓名</director> 这类纯文本写法。
			if text := strings.TrimSpace(string(t)); text != "" && person.Name == "" {
				person.Name = text
			}
		case xml.EndElement:
			return person, nil
		}
	}
}

// skipElement 跳过当前 XML 元素的整个子树，用于忽略未知字段。
func skipElement(dec *xml.Decoder) error {
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return nil
}

// parseIntPrefix 解析字符串开头连续数字，如 "90 min" -> 90。
func parseIntPrefix(value string) (int, bool) {
	value = strings.TrimSpace(value)
	end := 0
	for end < len(value) && value[end] >= '0' && value[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	number, err := strconv.Atoi(value[:end])
	if err != nil {
		return 0, false
	}
	return number, true
}

// nfoError 把 XML 解析错误包装成稳定的中文错误信息。
func nfoError(err error) error {
	if err == io.EOF {
		return errors.New("解析 NFO: 意外的文件结尾")
	}
	return fmt.Errorf("解析 NFO: %w", err)
}

// WriteNFO 把元数据写成确定性的 movie.nfo。
//
// 字段顺序、缩进和 XML 头都固定，未知元素按原样追加在已知字段之后。
// NFO 无法表达的 JSON 专有字段（ProviderIDs、CollectionType）会被静默
// 丢弃，但不会修改传入的 Metadata。
func WriteNFO(m *Metadata) ([]byte, error) {
	if m == nil {
		return nil, errors.New("sidecar: Metadata 不能为 nil")
	}
	data := m.clone()
	if err := data.Normalize(); err != nil {
		return nil, err
	}

	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteByte('\n')
	root := "movie"
	switch data.ItemType {
	case model.TypeSeries:
		root = "tvshow"
	case model.TypeSeason:
		root = "season"
	case model.TypeEpisode:
		root = "episodedetails"
	}
	fmt.Fprintf(&b, "<%s>\n", root)

	writeNFOString(&b, 2, "title", data.Title)
	writeNFOString(&b, 2, "originaltitle", data.OriginalTitle)
	writeNFOString(&b, 2, "sorttitle", data.SortTitle)
	writeNFOString(&b, 2, "plot", data.Overview)
	writeNFOInt(&b, 2, "year", data.Year)
	writeNFOString(&b, 2, "premiered", data.Premiered)
	if data.SeasonNumber != nil && data.ItemType == model.TypeSeason {
		writeNFOString(&b, 2, "seasonnumber", strconv.Itoa(*data.SeasonNumber))
	}
	if data.ItemType == model.TypeEpisode {
		if data.SeasonNumber != nil {
			writeNFOString(&b, 2, "season", strconv.Itoa(*data.SeasonNumber))
		}
		if data.EpisodeNumber != nil {
			writeNFOString(&b, 2, "episode", strconv.Itoa(*data.EpisodeNumber))
		}
	}
	if data.Rating != 0 {
		writeNFOString(&b, 2, "rating", strconv.FormatFloat(data.Rating, 'f', -1, 64))
	}
	writeNFOString(&b, 2, "officialrating", data.OfficialRating)
	writeNFOInt(&b, 2, "runtime", data.RuntimeMinutes)
	writeNFOString(&b, 2, "tagline", data.Tagline)
	writeNFOString(&b, 2, "format", data.Format)
	writeNFOString(&b, 2, "dateadded", data.DateAdded)
	writeNFOString(&b, 2, "datemodified", data.DateModified)
	writeNFOString(&b, 2, "studio", data.Studio)
	for _, genre := range data.Genres {
		writeNFOString(&b, 2, "genre", genre)
	}
	for _, tag := range data.Tags {
		writeNFOString(&b, 2, "tag", tag)
	}

	for _, idType := range sortedKeys(data.UniqueIDs) {
		writeNFOIndent(&b, 2)
		b.WriteString(`<uniqueid type="`)
		b.WriteString(escapeXMLText(idType))
		b.WriteString(`">`)
		b.WriteString(escapeXMLText(data.UniqueIDs[idType]))
		b.WriteString("</uniqueid>\n")
	}

	for _, person := range data.Actor {
		writeNFOActor(&b, person)
	}
	for _, person := range data.Director {
		writeNFOCredit(&b, "director", person)
	}
	for _, person := range data.Writer {
		writeNFOCredit(&b, "writer", person)
	}

	for _, extra := range data.Extra {
		extra = strings.TrimSpace(extra)
		if extra == "" {
			continue
		}
		writeNFOIndent(&b, 2)
		b.WriteString(extra)
		if !strings.HasSuffix(extra, "\n") {
			b.WriteByte('\n')
		}
	}

	fmt.Fprintf(&b, "</%s>\n", root)
	return b.Bytes(), nil
}

// DetectFormat 按扩展名判断 sidecar 格式，未知扩展名返回空字符串。
func DetectFormat(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".nfo":
		return SourceNFO
	case ".json":
		return SourceJSON
	default:
		return ""
	}
}

// writeNFOActor 按 Jellyfin 约定写出 actor 节点。
func writeNFOActor(b *bytes.Buffer, person PersonRef) {
	writeNFOIndent(b, 2)
	b.WriteString("<actor>\n")
	writeNFOString(b, 4, "name", person.Name)
	writeNFOString(b, 4, "role", person.Role)
	writeNFOString(b, 4, "thumb", person.Thumb)
	writeNFOString(b, 4, "order", strconv.Itoa(person.Order))
	writeNFOIndent(b, 2)
	b.WriteString("</actor>\n")
}

// writeNFOCredit 优先使用 Jellyfin 常见的纯文本写法；只有导演/编剧
// 带有额外字段时才展开成嵌套结构，保证数据可往返。
func writeNFOCredit(b *bytes.Buffer, tag string, person PersonRef) {
	if person.Role == "" && person.Thumb == "" && person.Order == 0 {
		writeNFOString(b, 2, tag, person.Name)
		return
	}
	writeNFOIndent(b, 2)
	b.WriteByte('<')
	b.WriteString(tag)
	b.WriteString(">\n")
	writeNFOString(b, 4, "name", person.Name)
	writeNFOString(b, 4, "role", person.Role)
	writeNFOString(b, 4, "thumb", person.Thumb)
	if person.Order != 0 {
		writeNFOString(b, 4, "order", strconv.Itoa(person.Order))
	}
	writeNFOIndent(b, 2)
	b.WriteString("</")
	b.WriteString(tag)
	b.WriteString(">\n")
}

// writeNFOString 写出非空字符串节点，自动缩进并转义 XML 特殊字符。
func writeNFOString(b *bytes.Buffer, indent int, tag, value string) {
	if value == "" {
		return
	}
	writeNFOIndent(b, indent)
	b.WriteByte('<')
	b.WriteString(tag)
	b.WriteByte('>')
	b.WriteString(escapeXMLText(value))
	b.WriteString("</")
	b.WriteString(tag)
	b.WriteString(">\n")
}

// writeNFOInt 写出正整数节点；0 或负数视为缺失。
func writeNFOInt(b *bytes.Buffer, indent int, tag string, value int) {
	if value <= 0 {
		return
	}
	writeNFOString(b, indent, tag, strconv.Itoa(value))
}

// writeNFOIndent 写入指定数量的空格缩进。
func writeNFOIndent(b *bytes.Buffer, indent int) {
	for i := 0; i < indent; i++ {
		b.WriteByte(' ')
	}
}

// escapeXMLText 转义 XML 文本节点内容。
func escapeXMLText(value string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(value))
	return b.String()
}

// sortedKeys 返回 map 的稳定排序键列表。
func sortedKeys(values map[string]string) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
