package api

import (
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

// canonicalPersonName 将人物姓名归一化为可比较形式：
// 全角转半角、片假名转平假名、日文新字体与常见繁体折叠为简体、小写化并剔除空白/标点/符号。
func canonicalPersonName(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		// 全角 ASCII（！～）转半角
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		} else if r == 0x3000 {
			continue
		}
		// 片假名（ァ-ヶ）折叠为平假名（ぁ-ゖ）
		if r >= 0x30A1 && r <= 0x30F6 {
			r -= 0x60
		}
		if folded, ok := personNameVariantMap[r]; ok {
			r = folded
		}
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// fuzzyMatchPersonName 对齐客户端分级匹配规则：
// 0=精确、1=前缀、2=包含、3=一处编辑距离近似（仅在归一化查询 >= 3 字符时启用）。
func fuzzyMatchPersonName(query, candidate string) (int, int, bool) {
	needle := canonicalPersonName(query)
	name := canonicalPersonName(candidate)
	if needle == "" || name == "" {
		return 0, 0, false
	}
	if name == needle {
		return 0, 0, true
	}
	if strings.HasPrefix(name, needle) {
		return 1, 0, true
	}
	if strings.Contains(name, needle) {
		return 2, 0, true
	}
	qRunes := []rune(needle)
	if len(qRunes) < 3 {
		return 0, 0, false
	}
	cRunes := []rune(name)
	dist, ok := oneEditSubstringDistance(qRunes, cRunes)
	if !ok {
		return 0, 0, false
	}
	return 3, dist, true
}

func bestFuzzyPersonMatch(query string, person *model.Person) (int, int, bool) {
	bestTier := 99
	bestDist := 99
	matched := false
	for _, field := range []string{person.Name, person.OriginalName} {
		if strings.TrimSpace(field) == "" {
			continue
		}
		tier, dist, ok := fuzzyMatchPersonName(query, field)
		if !ok {
			continue
		}
		if !matched || tier < bestTier || (tier == bestTier && dist < bestDist) {
			bestTier = tier
			bestDist = dist
			matched = true
		}
	}
	return bestTier, bestDist, matched
}

func oneEditSubstringDistance(query, candidate []rune) (int, bool) {
	lower := max(1, len(query)-1)
	upper := min(len(candidate), len(query)+1)
	if lower > upper {
		return 0, false
	}
	best := 2
	for length := lower; length <= upper; length++ {
		for start := 0; start <= len(candidate)-length; start++ {
			dist := boundedLevenshtein(query, candidate[start:start+length], best)
			if dist < best {
				best = dist
			}
			if best == 0 {
				return 0, true
			}
		}
	}
	if best <= 1 {
		return best, true
	}
	return 0, false
}

func boundedLevenshtein(lhs, rhs []rune, limit int) int {
	diff := len(lhs) - len(rhs)
	if diff < 0 {
		diff = -diff
	}
	if diff >= limit {
		return limit
	}
	prev := make([]int, len(rhs)+1)
	curr := make([]int, len(rhs)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, l := range lhs {
		curr[0] = i + 1
		rowMin := curr[0]
		for j, r := range rhs {
			cost := 0
			if l != r {
				cost = 1
			}
			curr[j+1] = min(prev[j+1]+1, min(curr[j]+1, prev[j]+cost))
			if curr[j+1] < rowMin {
				rowMin = curr[j+1]
			}
		}
		if rowMin >= limit {
			return limit
		}
		prev, curr = curr, prev
	}
	return prev[len(rhs)]
}

var personNameVariantMap = map[rune]rune{
	// 日文新字体与异体字
	'亜': '亚', '亞': '亚', '悪': '恶', '惡': '恶', '圧': '压', '壓': '压',
	'囲': '围', '圍': '围', '隠': '隐', '隱': '隐', '営': '营', '營': '营',
	'栄': '荣', '榮': '荣', '駅': '驿', '驛': '驿', '円': '圆', '圓': '圆',
	'塩': '盐', '鹽': '盐', '縁': '缘', '緣': '缘', '艶': '艳', '豔': '艳',
	'応': '应', '應': '应', '桜': '樱', '櫻': '樱', '穏': '稳', '穩': '稳',
	'仮': '假', '価': '价', '價': '价', '絵': '绘', '繪': '绘', '壊': '坏',
	'壞': '坏', '懐': '怀', '懷': '怀', '拡': '扩', '擴': '扩', '殻': '壳',
	'殼': '壳', '覚': '觉', '覺': '觉', '楽': '乐', '樂': '乐', '渇': '渴',
	'鎌': '镰', '陥': '陷', '巻': '卷', '転': '转', '轉': '转', '児': '儿',
	'兒': '儿', '剣': '剑', '劍': '剑', '検': '检', '檢': '检', '険': '险',
	'險': '险', '験': '验', '驗': '验', '県': '县', '縣': '县', '顕': '显',
	'顯': '显', '権': '权', '權': '权', '観': '观', '觀': '观', '勧': '劝',
	'勸': '劝', '歓': '欢', '歡': '欢', '遅': '迟', '遲': '迟', '鋳': '铸',
	'酔': '醉', '粋': '粹', '髄': '髓', '瀬': '濑', '瀨': '濑', '沢': '泽',
	'澤': '泽', '浜': '滨', '濱': '滨', '嶋': '岛', '嶌': '岛', '島': '岛',
	'穂': '穗', '峯': '峰', '徳': '德', '恵': '惠', '眞': '真', '実': '实',
	'實': '实', '寳': '宝', '寶': '宝', '竜': '龙', '龍': '龙', '滝': '泷',
	'瀧': '泷', '渋': '涩', '圏': '圈', '姫': '姬', '遼': '辽', '郷': '乡',
	'鄉': '乡', '響': '响', '斎': '斋', '齋': '斋', '齊': '齐', '蔵': '藏',
	'臓': '脏', '髪': '发', '髮': '发', '鷗': '鸥', '髙': '高', '﨑': '崎',
	'邊': '边', '邉': '边', '神': '神', '塚': '塚', '堯': '尧', '槇': '槙',
	// 常见中文繁体演员名用字
	'愛': '爱', '優': '优', '紗': '纱', '綾': '绫', '麗': '丽', '華': '华',
	'蘭': '兰', '蓮': '莲', '葉': '叶', '遙': '遥', '藍': '蓝', '靜': '静',
	'陽': '阳', '雲': '云', '鳳': '凤', '飛': '飞', '馬': '马', '鳥': '鸟',
	'橋': '桥', '樹': '树', '淺': '浅', '蒼': '苍', '條': '条', '倉': '仓',
	'綺': '绮', '結': '结', '織': '织', '詩': '诗', '語': '语', '誠': '诚',
	'戀': '恋', '寧': '宁', '寬': '宽', '嵐': '岚', '嶺': '岭', '岡': '冈',
	'慶': '庆', '憲': '宪', '悅': '悦', '暢': '畅', '曉': '晓', '歐': '欧',
	'歲': '岁', '歸': '归', '氣': '气', '涼': '凉', '溫': '温', '漢': '汉',
	'滿': '满', '潤': '润', '潔': '洁', '凜': '凛', '燦': '灿', '瑩': '莹',
	'瑤': '瑶', '瑪': '玛', '瓊': '琼', '環': '环', '禮': '礼', '禎': '祯',
	'穎': '颖', '紅': '红', '紋': '纹', '細': '细', '終': '终', '紹': '绍',
	'經': '经', '維': '维', '緋': '绯', '綿': '绵', '綠': '绿', '緒': '绪',
	'線': '线', '編': '编', '總': '总', '續': '续', '聖': '圣', '聯': '联',
	'聰': '聪', '聲': '声', '藝': '艺', '螢': '萤', '衛': '卫', '裝': '装',
	'親': '亲', '諾': '诺', '謙': '谦', '謹': '谨', '貝': '贝', '貞': '贞',
	'貴': '贵', '賀': '贺', '賢': '贤', '賴': '赖', '輝': '辉', '邁': '迈',
	'鄭': '郑', '鄰': '邻', '鈴': '铃', '銀': '银', '錦': '锦', '鏡': '镜',
	'鐘': '钟', '長': '长', '門': '门', '開': '开', '閑': '闲', '關': '关',
	'陸': '陆', '陳': '陈', '雙': '双', '雜': '杂', '離': '离', '霧': '雾',
	'靈': '灵', '韓': '韩', '韻': '韵', '順': '顺', '須': '须', '頭': '头',
	'頻': '频', '顏': '颜', '風': '风', '飄': '飘', '駿': '骏', '騎': '骑',
	'魚': '鱼', '鳴': '鸣', '鴻': '鸿', '鶴': '鹤', '鷹': '鹰', '麥': '麦',
	'黃': '黄', '龜': '龟', '廣': '广', '楓': '枫', '夢': '梦',
}

// --- 三围与罩杯解析与筛选 ---

type personMeasurements struct {
	Bust  *float64 `json:"bust,omitempty"`
	Waist *float64 `json:"waist,omitempty"`
	Hips  *float64 `json:"hips,omitempty"`
	Cup   string   `json:"cup,omitempty"`
}

const (
	measureNum     = `(\d{1,3}(?:\.\d+)?)`
	measureUnit    = `(?:\s*(cm|厘米|公分|センチメートル|センチ|inches|inch|in|英寸|インチ|["″]))?`
	measureDivider = `\s*[-–—/~〜～・]\s*`
	measureTriple  = measureNum + measureDivider + measureNum + measureDivider + measureNum + measureUnit
)

var (
	rePackedTriple = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b\s*[:=]?\s*` + measureNum + `\s*[-/・]?\s*w\s*[:=]?\s*` + measureNum + `\s*[-/・]?\s*h\s*[:=]?\s*` + measureNum + measureUnit)
	reMarkedTriple = regexp.MustCompile(`(?i)(?:三围|三圍|身材尺寸|スリーサイズ|\bmeasurements\b|\bb\s*[/\-]?\s*w\s*[/\-]?\s*h\b)\s*[:：=]?\s*` + measureTriple)
	reNamedBust    = regexp.MustCompile(`(?i)(?:胸围|胸圍|胸囲|バスト|\bbust\b)\s*[:：=]?\s*` + measureNum + measureUnit)
	reNamedWaist   = regexp.MustCompile(`(?i)(?:腰围|腰圍|腰囲|ウエスト|\bwaist\b)\s*[:：=]?\s*` + measureNum + measureUnit)
	reNamedHips    = regexp.MustCompile(`(?i)(?:臀围|臀圍|臀囲|ヒップ|\bhips?\b)\s*[:：=]?\s*` + measureNum + measureUnit)
	reShortBust    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b\s*[:：=]?\s*` + measureNum + measureUnit)
	reShortWaist   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])w\s*[:：=]?\s*` + measureNum + measureUnit)
	reShortHips    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])h\s*[:：=]?\s*` + measureNum + measureUnit)
	reCupSuffix    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])([a-z]{1,3})\s*(?:罩杯|杯|カップ|cup\b)`)
	reCupPrefix    = regexp.MustCompile(`(?i)(?:罩杯(?:尺寸)?|カップ(?:サイズ)?|\bcup(?:\s+size)?\b)\s*[:：=]?\s*([a-z]{1,3})(?:$|[^a-z])`)
)

func normalizeASCIIFullwidth(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		b.WriteRune(r)
	}
	return b.String()
}

func normalizeCupCode(raw string) (string, bool) {
	cleaned := strings.ToUpper(strings.TrimSpace(normalizeASCIIFullwidth(raw)))
	if len(cleaned) < 1 || len(cleaned) > 3 {
		return "", false
	}
	first := cleaned[0]
	if first < 'A' || first > 'Z' {
		return "", false
	}
	for i := 1; i < len(cleaned); i++ {
		if cleaned[i] != first {
			return "", false
		}
	}
	return cleaned, true
}

func measurementToCM(rawNum, rawUnit string) *float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(rawNum), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(rawUnit)) {
	case "in", "inch", "inches", "英寸", "インチ", `"`, "″":
		v = (v * 254.0) / 100.0
	}
	return &v
}

func uniqueMeasurementMatch(re *regexp.Regexp, text string) *float64 {
	matches := re.FindAllStringSubmatch(text, -1)
	var found *float64
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		v := measurementToCM(m[1], m[2])
		if v == nil {
			continue
		}
		if found == nil {
			found = v
		} else if *found != *v {
			return nil
		}
	}
	return found
}

func parseCupFromText(text string) string {
	norm := normalizeASCIIFullwidth(text)
	var found string
	for _, re := range []*regexp.Regexp{reCupSuffix, reCupPrefix} {
		for _, m := range re.FindAllStringSubmatch(norm, -1) {
			if len(m) < 2 {
				continue
			}
			cup, ok := normalizeCupCode(m[1])
			if !ok {
				continue
			}
			if found == "" {
				found = cup
			} else if found != cup {
				return ""
			}
		}
	}
	return found
}

func parsePersonMeasurements(person *model.Person) personMeasurements {
	if person == nil {
		return personMeasurements{}
	}
	norm := normalizeASCIIFullwidth(person.Overview)
	res := personMeasurements{
		Cup: parseCupFromText(norm),
	}
	if m := rePackedTriple.FindStringSubmatch(norm); len(m) >= 5 {
		res.Bust = measurementToCM(m[1], m[4])
		res.Waist = measurementToCM(m[2], m[4])
		res.Hips = measurementToCM(m[3], m[4])
	} else if m := reMarkedTriple.FindStringSubmatch(norm); len(m) >= 5 {
		res.Bust = measurementToCM(m[1], m[4])
		res.Waist = measurementToCM(m[2], m[4])
		res.Hips = measurementToCM(m[3], m[4])
	}
	sBust := uniqueMeasurementMatch(reShortBust, norm)
	sWaist := uniqueMeasurementMatch(reShortWaist, norm)
	sHips := uniqueMeasurementMatch(reShortHips, norm)
	shortCount := 0
	for _, v := range []*float64{sBust, sWaist, sHips} {
		if v != nil {
			shortCount++
		}
	}
	if res.Bust == nil {
		if v := uniqueMeasurementMatch(reNamedBust, norm); v != nil {
			res.Bust = v
		} else if shortCount >= 2 {
			res.Bust = sBust
		}
	}
	if res.Waist == nil {
		if v := uniqueMeasurementMatch(reNamedWaist, norm); v != nil {
			res.Waist = v
		} else if shortCount >= 2 {
			res.Waist = sWaist
		}
	}
	if res.Hips == nil {
		if v := uniqueMeasurementMatch(reNamedHips, norm); v != nil {
			res.Hips = v
		} else if shortCount >= 2 {
			res.Hips = sHips
		}
	}
	if res.Cup == "" && len(person.Tags) > 0 {
		res.Cup = parseCupFromText(strings.Join(person.Tags, "\n"))
	}
	return res
}

func validateMeasurementCriteria(c *userstore.ActorMeasurementCriteria) (*userstore.ActorMeasurementCriteria, int) {
	if c == nil || c.IsEmpty() {
		return nil, CodeOK
	}
	ranges := [][2]*float64{
		{c.BustMin, c.BustMax},
		{c.WaistMin, c.WaistMax},
		{c.HipsMin, c.HipsMax},
	}
	for _, pair := range ranges {
		for _, v := range pair {
			if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v <= 0) {
				return nil, CodeOutOfRange
			}
		}
		if pair[0] != nil && pair[1] != nil && *pair[0] > *pair[1] {
			return nil, CodeOutOfRange
		}
	}
	if len(c.Cups) > 20 {
		return nil, CodeOutOfRange
	}
	normalizedCups := make([]string, 0, len(c.Cups))
	seen := make(map[string]struct{}, len(c.Cups))
	for _, raw := range c.Cups {
		cup, ok := normalizeCupCode(raw)
		if !ok {
			return nil, CodeInvalidParam
		}
		if _, dup := seen[cup]; !dup {
			seen[cup] = struct{}{}
			normalizedCups = append(normalizedCups, cup)
		}
	}
	out := *c
	out.Cups = normalizedCups
	return &out, CodeOK
}

func parseMeasurementQueryParams(query url.Values) (*userstore.ActorMeasurementCriteria, int) {
	var c userstore.ActorMeasurementCriteria
	parseOpt := func(key string) (*float64, int) {
		raw := strings.TrimSpace(query.Get(key))
		if raw == "" {
			return nil, CodeOK
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, CodeInvalidParam
		}
		return &v, CodeOK
	}
	var code int
	if c.BustMin, code = parseOpt("min_bust"); code != CodeOK {
		return nil, code
	}
	if c.BustMax, code = parseOpt("max_bust"); code != CodeOK {
		return nil, code
	}
	if c.WaistMin, code = parseOpt("min_waist"); code != CodeOK {
		return nil, code
	}
	if c.WaistMax, code = parseOpt("max_waist"); code != CodeOK {
		return nil, code
	}
	if c.HipsMin, code = parseOpt("min_hips"); code != CodeOK {
		return nil, code
	}
	if c.HipsMax, code = parseOpt("max_hips"); code != CodeOK {
		return nil, code
	}
	if rawCups := splitCSV(query.Get("cups")); len(rawCups) > 0 {
		c.Cups = rawCups
	}
	return validateMeasurementCriteria(&c)
}

func matchesMeasurementCriteria(m personMeasurements, c *userstore.ActorMeasurementCriteria) bool {
	if c == nil || c.IsEmpty() {
		return true
	}
	matchRange := func(v, minV, maxV *float64) bool {
		if minV == nil && maxV == nil {
			return true
		}
		if v == nil {
			return false
		}
		if minV != nil && *v < *minV {
			return false
		}
		if maxV != nil && *v > *maxV {
			return false
		}
		return true
	}
	if !matchRange(m.Bust, c.BustMin, c.BustMax) ||
		!matchRange(m.Waist, c.WaistMin, c.WaistMax) ||
		!matchRange(m.Hips, c.HipsMin, c.HipsMax) {
		return false
	}
	if len(c.Cups) > 0 {
		if m.Cup == "" {
			return false
		}
		matched := false
		for _, cup := range c.Cups {
			if m.Cup == cup {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}
