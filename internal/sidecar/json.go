package sidecar

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// jsonSchemaVersion 是当前支持的 JSON sidecar 信封版本。
const jsonSchemaVersion = 1

// jsonItemType 是影片 sidecar 的固定条目类型。
const jsonItemType = "Movie"

// ErrUnsupportedSchemaVersion 表示 JSON sidecar 的 schema_version 不受支持。
//
// 上层应把该错误映射成 API 错误码 1705，而不是当作文件损坏处理。
var ErrUnsupportedSchemaVersion = errors.New("sidecar: 不支持的 JSON schema_version")

// jsonEnvelope 是 JSON sidecar 的固定信封。
type jsonEnvelope struct {
	SchemaVersion int                        `json:"schema_version"`
	Type          string                     `json:"type"`
	Item          *Metadata                  `json:"item"`
	ExtraJSON     map[string]json.RawMessage `json:"-"`
}

var knownMetadataJSONFields = func() map[string]struct{} {
	fields := make(map[string]struct{})
	typ := reflect.TypeOf(Metadata{})
	for i := 0; i < typ.NumField(); i++ {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			fields[name] = struct{}{}
		}
	}
	fields["actor"] = struct{}{}
	fields["director"] = struct{}{}
	fields["writer"] = struct{}{}
	return fields
}()

var knownEnvelopeJSONFields = map[string]struct{}{
	"schema_version": {},
	"type":           {},
	"item":           {},
}

var knownPersonJSONFields = map[string]struct{}{
	"name":  {},
	"role":  {},
	"thumb": {},
	"order": {},
}

// UnmarshalJSON 保留 JSON sidecar 顶层扩展字段。
func (e *jsonEnvelope) UnmarshalJSON(data []byte) error {
	type envelopeAlias jsonEnvelope
	var decoded envelopeAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*e = jsonEnvelope(decoded)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for key := range knownEnvelopeJSONFields {
		delete(raw, key)
	}
	if len(raw) == 0 {
		e.ExtraJSON = nil
	} else {
		e.ExtraJSON = raw
	}
	return nil
}

// MarshalJSON 写回顶层扩展字段；标准字段始终使用当前信封值。
func (e jsonEnvelope) MarshalJSON() ([]byte, error) {
	type envelopeAlias jsonEnvelope
	data, err := json.Marshal(envelopeAlias(e))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for key, value := range e.ExtraJSON {
		if _, known := knownEnvelopeJSONFields[key]; known {
			continue
		}
		fields[key] = append(json.RawMessage(nil), value...)
	}
	return json.Marshal(fields)
}

// UnmarshalJSON 保留人物对象中无法映射的扩展字段。
func (p *PersonRef) UnmarshalJSON(data []byte) error {
	type personAlias PersonRef
	var decoded personAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*p = PersonRef(decoded)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for key := range knownPersonJSONFields {
		delete(raw, key)
	}
	if len(raw) == 0 {
		p.ExtraJSON = nil
	} else {
		p.ExtraJSON = raw
	}
	return nil
}

// MarshalJSON 写回人物扩展字段；标准字段始终使用当前模型值。
func (p PersonRef) MarshalJSON() ([]byte, error) {
	type personAlias PersonRef
	data, err := json.Marshal(personAlias(p))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for key, value := range p.ExtraJSON {
		if _, known := knownPersonJSONFields[key]; known {
			continue
		}
		fields[key] = append(json.RawMessage(nil), value...)
	}
	return json.Marshal(fields)
}

// UnmarshalJSON 在标准 snake_case 字段之外，兼容手写 sidecar 常见的
// actor/director/writer 单数字段名。写出时始终使用复数形式。
func (m *Metadata) UnmarshalJSON(data []byte) error {
	type metadataAlias Metadata
	aux := struct {
		*metadataAlias
		ActorAlias    []PersonRef `json:"actor"`
		DirectorAlias []PersonRef `json:"director"`
		WriterAlias   []PersonRef `json:"writer"`
	}{metadataAlias: (*metadataAlias)(m)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if len(m.Actor) == 0 {
		m.Actor = aux.ActorAlias
	}
	if len(m.Director) == 0 {
		m.Director = aux.DirectorAlias
	}
	if len(m.Writer) == 0 {
		m.Writer = aux.WriterAlias
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for key := range knownMetadataJSONFields {
		delete(raw, key)
	}
	if len(raw) == 0 {
		m.ExtraJSON = nil
	} else {
		m.ExtraJSON = raw
	}
	return nil
}

// MarshalJSON 保留解析时发现的未知 item 字段；已知字段始终使用当前模型值。
func (m Metadata) MarshalJSON() ([]byte, error) {
	type metadataAlias Metadata
	data, err := json.Marshal(metadataAlias(m))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for key, value := range m.ExtraJSON {
		if _, known := knownMetadataJSONFields[key]; known {
			continue
		}
		fields[key] = append(json.RawMessage(nil), value...)
	}
	return json.Marshal(fields)
}

// ParseJSON 解析 JSON sidecar 信封。
//
// schema_version 不是 1 时返回包装了 ErrUnsupportedSchemaVersion 的错误；
// item 缺失时得到一份空元数据，方便上层统一处理。
func ParseJSON(data []byte) (*Metadata, error) {
	var envelope jsonEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("解析 JSON sidecar: %w", err)
	}
	if envelope.SchemaVersion != jsonSchemaVersion {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedSchemaVersion, envelope.SchemaVersion)
	}
	m := envelope.Item
	if m == nil {
		m = &Metadata{}
	}
	m.ExtraEnvelopeJSON = cloneRawMessageMap(envelope.ExtraJSON)
	m.Source = SourceJSON
	m.ItemType = tvItemType(envelope.Type)
	if err := m.Normalize(); err != nil {
		return nil, err
	}
	return m, nil
}

// WriteJSON 把元数据写成确定性的 JSON sidecar。
//
// 顶层始终是 schema_version/type/item 信封；item 使用 Metadata 的
// snake_case 字段名。map 由 encoding/json 按 key 排序，切片顺序保持原样。
func WriteJSON(m *Metadata) ([]byte, error) {
	if m == nil {
		return nil, errors.New("sidecar: Metadata 不能为 nil")
	}
	item := m.clone()
	if err := item.Normalize(); err != nil {
		return nil, err
	}
	envelope := jsonEnvelope{
		SchemaVersion: jsonSchemaVersion,
		Type:          jsonItemType,
		Item:          item,
		ExtraJSON:     cloneRawMessageMap(item.ExtraEnvelopeJSON),
	}
	if item.ItemType != "" {
		envelope.Type = strings.ToLower(item.ItemType)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	// sidecar 里可能出现 <set> 之类的原始 XML，不要让 JSON 再把它转成
	// \u003c 转义序列而影响人读。
	enc.SetEscapeHTML(false)
	if err := enc.Encode(envelope); err != nil {
		return nil, fmt.Errorf("写出 JSON sidecar: %w", err)
	}
	return b.Bytes(), nil
}
