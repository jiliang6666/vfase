package index

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"vfast/internal/model"
)

func TestBuildWithFeaturesContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ix, err := BuildWithFeaturesContext(ctx, []model.Item{{ID: "x"}}, nil, nil)
	if !errors.Is(err, context.Canceled) || ix != nil {
		t.Fatalf("build = %+v, err=%v", ix, err)
	}
}

type cancelAfterContext struct {
	context.Context
	calls atomic.Int32
	after int32
}

func (c *cancelAfterContext) Err() error {
	if c.calls.Add(1) >= c.after {
		return context.Canceled
	}
	return nil
}

func TestBuildWithFeaturesContextCancelsMidBuild(t *testing.T) {
	items := make([]model.Item, 1_000)
	for i := range items {
		items[i] = model.Item{
			ID:        fmt.Sprintf("cancel-%04d", i),
			Name:      fmt.Sprintf("Cancel %04d", i),
			LibraryID: "lib",
			Type:      model.TypeMovie,
		}
	}
	ctx := &cancelAfterContext{Context: context.Background(), after: 8}
	ix, err := BuildWithFeaturesContext(ctx, items, nil, nil)
	if !errors.Is(err, context.Canceled) || ix != nil {
		t.Fatalf("mid-build cancel returned index=%+v err=%v", ix, err)
	}
	if ctx.calls.Load() < 8 {
		t.Fatalf("context was not checked during build: %d", ctx.calls.Load())
	}
}

// testLibraries 是合成数据使用的媒体库。
var testLibraries = []string{"lib-a", "lib-b", "lib-c", "lib-d"}

// testPeople 构造 20 位合成人物。
func testPeople() []model.Person {
	people := make([]model.Person, 20)
	for i := range people {
		people[i] = model.Person{
			ID:   fmt.Sprintf("p%02d", i),
			Name: fmt.Sprintf("Person %02d", i),
		}
	}
	return people
}

// testItems 构造 200 条合成条目，覆盖多库、多类型、多年份与共享演员。
func testItems() []model.Item {
	types := []string{model.TypeMovie, model.TypeSeries, model.TypeEpisode}
	items := make([]model.Item, 0, 200)
	for i := 0; i < 200; i++ {
		item := model.Item{
			ID:             fmt.Sprintf("item-%03d", i),
			LibraryID:      testLibraries[i%len(testLibraries)],
			Type:           types[i%len(types)],
			Name:           fmt.Sprintf("Title %03d", i),
			OriginalTitle:  fmt.Sprintf("Original %03d", i),
			ProductionYear: 2000 + i%16,
			Overview:       fmt.Sprintf("Overview %03d", i),
			RuntimeTicks:   100,
			DateCreated:    fmt.Sprintf("2024-01-%02dT00:00:00Z", i%28+1),
			UpdatedAt:      int64(1_700_000_000 + i),
			Path:           fmt.Sprintf("/media/%03d.mkv", i),
			Folder:         fmt.Sprintf("/media/%03d", i),
		}
		if i%7 == 0 {
			item.Overview = ""
		}
		if i%6 == 0 {
			item.RuntimeTicks = 0
		}
		if i%5 != 0 {
			item.Images = []model.Image{{
				Type: model.ImagePrimary,
				Path: fmt.Sprintf("/media/%03d/poster.jpg", i),
			}}
		}
		item.Genres = []string{"Action"}
		if i%2 == 0 {
			item.Genres = append(item.Genres, "Drama")
		}
		if i%3 == 0 {
			item.Genres = append(item.Genres, "Comedy")
		}
		item.Tags = []string{"tag-a"}
		if i%3 == 0 {
			item.Tags = append(item.Tags, "tag-b")
		}
		item.Studios = []string{"studio-x"}
		if i%2 == 1 {
			item.Studios = []string{"studio-y"}
		}
		if i%10 == 0 {
			item.Studios = append(item.Studios, "studio-z")
		}
		first := i % 20
		second := (i + 7) % 20
		director := (i + 3) % 20
		item.People = []model.ItemPerson{
			{PersonID: fmt.Sprintf("p%02d", first), Name: fmt.Sprintf("Person %02d", first), Type: model.RoleActor},
			{PersonID: fmt.Sprintf("p%02d", second), Name: fmt.Sprintf("Person %02d", second), Type: model.RoleActor},
			{PersonID: fmt.Sprintf("p%02d", director), Name: fmt.Sprintf("Person %02d", director), Type: model.RoleDirector},
		}
		// 让两条条目共享同一个排序键，用于验证条目删除后的游标续页。
		if i == 5 || i == 105 {
			item.SortName = "Title 005"
		}
		items = append(items, item)
	}
	return items
}

// idsWhere 返回满足条件的条目 ID 集合。
func idsWhere(items []model.Item, predicate func(model.Item) bool) map[string]bool {
	ids := make(map[string]bool)
	for _, item := range items {
		if predicate(item) {
			ids[item.ID] = true
		}
	}
	return ids
}

// containsPerson 判断条目是否关联指定人物。
func containsPerson(item model.Item, personID string) bool {
	for _, ref := range item.People {
		if ref.PersonID == personID {
			return true
		}
	}
	return false
}

// containsActor 判断条目是否关联名称包含关键词的演员。
func containsActor(item model.Item, keyword string) bool {
	for _, ref := range item.People {
		if isActor(ref) && strings.Contains(strings.ToLower(ref.Name), strings.ToLower(keyword)) {
			return true
		}
	}
	return false
}

// hasValue 判断条目是否含有指定维度取值。
func hasValue(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), target) {
			return true
		}
	}
	return false
}

func TestBuildLookupsAndStats(t *testing.T) {
	ix := Build(testItems(), testPeople())

	if ix.Len() != 200 {
		t.Fatalf("Len 期望 200，实际 %d", ix.Len())
	}
	stats := ix.Stats()
	if stats.Items != 200 || stats.People != 20 || stats.Libraries != 4 {
		t.Fatalf("Stats 不符合预期: %+v", stats)
	}
	if stats.Types[model.TypeMovie] != 67 || stats.Types[model.TypeSeries] != 67 || stats.Types[model.TypeEpisode] != 66 {
		t.Fatalf("类型分布不符合预期: %+v", stats.Types)
	}

	item, ok := ix.Item("item-042")
	if !ok || item.Name != "Title 042" {
		t.Fatalf("Item 查询失败: %+v, %v", item, ok)
	}
	if _, ok := ix.Item("missing"); ok {
		t.Fatal("不存在的条目不应命中")
	}
	person, ok := ix.Person("p07")
	if !ok || person.Name != "Person 07" {
		t.Fatalf("Person 查询失败: %+v, %v", person, ok)
	}
	if _, ok := ix.Person("missing"); ok {
		t.Fatal("不存在的人物不应命中")
	}

	second := Build(testItems(), testPeople())
	if second.Version() <= ix.Version() {
		t.Fatalf("每次 Build 版本号应自增: %d -> %d", ix.Version(), second.Version())
	}
}

func TestItemsFilters(t *testing.T) {
	items := testItems()
	ix := Build(items, testPeople())

	cases := []struct {
		name string
		q    Query
		want map[string]bool
	}{
		{
			name: "多库取并集",
			q:    Query{LibraryIDs: []string{"lib-b", "lib-d"}, Limit: 500},
			want: idsWhere(items, func(item model.Item) bool {
				return item.LibraryID == "lib-b" || item.LibraryID == "lib-d"
			}),
		},
		{
			name: "类型",
			q:    Query{Type: model.TypeMovie, Limit: 500},
			want: idsWhere(items, func(item model.Item) bool { return item.Type == model.TypeMovie }),
		},
		{
			name: "多年份",
			q:    Query{Years: []int{2001, 2005}, Limit: 500},
			want: idsWhere(items, func(item model.Item) bool {
				return item.ProductionYear == 2001 || item.ProductionYear == 2005
			}),
		},
		{
			name: "人物任意角色",
			q:    Query{PersonID: "p03", Limit: 500},
			want: idsWhere(items, func(item model.Item) bool { return containsPerson(item, "p03") }),
		},
		{
			name: "关键词命中演员名",
			q:    Query{Query: "Person 03", Limit: 500},
			want: idsWhere(items, func(item model.Item) bool { return containsActor(item, "Person 03") }),
		},
		{
			name: "关键词命中名称",
			q:    Query{Query: "Title 12", Limit: 500},
			want: idsWhere(items, func(item model.Item) bool {
				return strings.Contains(strings.ToLower(item.Name), "title 12")
			}),
		},
		{
			name: "类型标签内部取并集",
			q:    Query{Genres: []string{"Drama", "Comedy"}, Limit: 500},
			want: idsWhere(items, func(item model.Item) bool {
				return hasValue(item.Genres, "Drama") || hasValue(item.Genres, "Comedy")
			}),
		},
		{
			name: "标签",
			q:    Query{Tags: []string{"tag-b"}, Limit: 500},
			want: idsWhere(items, func(item model.Item) bool { return hasValue(item.Tags, "tag-b") }),
		},
		{
			name: "工作室",
			q:    Query{Studios: []string{"studio-z"}, Limit: 500},
			want: idsWhere(items, func(item model.Item) bool { return hasValue(item.Studios, "studio-z") }),
		},
		{
			name: "多维度取交集",
			q: Query{
				LibraryIDs: []string{"lib-a"},
				Type:       model.TypeMovie,
				Years:      []int{2004, 2008},
				Genres:     []string{"Drama"},
				Tags:       []string{"tag-a"},
				Studios:    []string{"studio-x"},
				Query:      "Title",
				Limit:      500,
			},
			want: idsWhere(items, func(item model.Item) bool {
				return item.LibraryID == "lib-a" &&
					item.Type == model.TypeMovie &&
					(item.ProductionYear == 2004 || item.ProductionYear == 2008) &&
					hasValue(item.Genres, "Drama") &&
					hasValue(item.Tags, "tag-a") &&
					hasValue(item.Studios, "studio-x") &&
					strings.Contains(strings.ToLower(item.Name), "title")
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page, err := ix.Items(tc.q)
			if err != nil {
				t.Fatalf("查询失败: %v", err)
			}
			if len(page.Items) != len(tc.want) {
				t.Fatalf("命中数期望 %d，实际 %d", len(tc.want), len(page.Items))
			}
			for _, item := range page.Items {
				if !tc.want[item.ID] {
					t.Fatalf("结果包含不应命中的条目 %s", item.ID)
				}
			}
		})
	}
}

func TestItemsCursorPaging(t *testing.T) {
	ix := Build(testItems(), testPeople())

	for _, order := range []string{"asc", "desc"} {
		t.Run(order, func(t *testing.T) {
			full, err := ix.Items(Query{Sort: SortName, Order: order, Limit: 500, WithTotal: true})
			if err != nil {
				t.Fatalf("全量查询失败: %v", err)
			}
			if full.Total != 200 {
				t.Fatalf("全量 Total 期望 200，实际 %d", full.Total)
			}
			fullIDs := itemIDs(full.Items)

			var got []string
			cursor := ""
			for pageIndex := 0; ; pageIndex++ {
				if pageIndex > 100 {
					t.Fatal("分页未结束，疑似游标无法推进")
				}
				page, err := ix.Items(Query{
					Sort:      SortName,
					Order:     order,
					Limit:     17,
					Cursor:    cursor,
					WithTotal: true,
				})
				if err != nil {
					t.Fatalf("第 %d 页失败: %v", pageIndex, err)
				}
				if len(page.Items) > 17 {
					t.Fatalf("limit 未生效: %d", len(page.Items))
				}
				if page.Total != 200 {
					t.Fatalf("Total 期望 200，实际 %d", page.Total)
				}
				got = append(got, itemIDs(page.Items)...)
				if page.NextCursor == "" {
					break
				}
				cursor = page.NextCursor
			}

			if strings.Join(got, ",") != strings.Join(fullIDs, ",") {
				t.Fatalf("分页结果与全量顺序不一致\n分页: %v\n全量: %v", got, fullIDs)
			}
			if len(unique(got)) != 200 {
				t.Fatalf("分页出现重复或遗漏: %d", len(unique(got)))
			}
		})
	}

	defaultPage, err := ix.Items(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(defaultPage.Items) != DefaultLimit {
		t.Fatalf("默认 limit 期望 %d，实际 %d", DefaultLimit, len(defaultPage.Items))
	}
	if defaultPage.Total != 0 {
		t.Fatalf("未请求 Total 时应为 0，实际 %d", defaultPage.Total)
	}
	if got := resolveLimit(MaxLimit * 2); got != MaxLimit {
		t.Fatalf("limit 上限期望 %d，实际 %d", MaxLimit, got)
	}
}

func TestItemsSortOrder(t *testing.T) {
	items := testItems()
	ix := Build(items, testPeople())

	nameExpected := append([]model.Item(nil), items...)
	sort.Slice(nameExpected, func(i, j int) bool {
		left, right := testNameKey(nameExpected[i]), testNameKey(nameExpected[j])
		if left != right {
			return left < right
		}
		return nameExpected[i].ID < nameExpected[j].ID
	})
	assertItemOrder(t, ix, Query{Sort: SortName, Limit: 500}, itemIDs(nameExpected))
	reversed := append([]string(nil), itemIDs(nameExpected)...)
	reverseStrings(reversed)
	assertItemOrder(t, ix, Query{Sort: SortName, Order: "desc", Limit: 500}, reversed)

	yearExpected := append([]model.Item(nil), items...)
	sort.Slice(yearExpected, func(i, j int) bool {
		if yearExpected[i].ProductionYear != yearExpected[j].ProductionYear {
			return yearExpected[i].ProductionYear < yearExpected[j].ProductionYear
		}
		return yearExpected[i].ID < yearExpected[j].ID
	})
	assertItemOrder(t, ix, Query{Sort: SortYear, Limit: 500}, itemIDs(yearExpected))

	addedExpected := append([]model.Item(nil), items...)
	sort.Slice(addedExpected, func(i, j int) bool {
		left, right := testAddedKey(t, addedExpected[i]), testAddedKey(t, addedExpected[j])
		if left != right {
			return left < right
		}
		return addedExpected[i].ID < addedExpected[j].ID
	})
	assertItemOrder(t, ix, Query{Sort: SortAdded, Limit: 500}, itemIDs(addedExpected))

	// date_created 缺失时回退 updated_at。
	fallback := []model.Item{
		{ID: "dated", Name: "Dated", DateCreated: "2020-01-01T00:00:00Z", UpdatedAt: 50},
		{ID: "new", Name: "New", UpdatedAt: 200},
		{ID: "old", Name: "Old", UpdatedAt: 100},
	}
	fallbackIndex := Build(fallback, nil)
	assertItemOrder(t, fallbackIndex, Query{Sort: SortAdded, Limit: 10}, []string{"old", "new", "dated"})
}

func TestCursorSurvivesRebuild(t *testing.T) {
	items := testItems()
	people := testPeople()

	first := Build(items, people)
	full, err := first.Items(Query{Sort: SortName, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	page1, err := first.Items(Query{Sort: SortName, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page1.NextCursor == "" {
		t.Fatal("第一页应返回下一页游标")
	}

	second := Build(items, people)
	if second.Version() == first.Version() {
		t.Fatal("重建后版本号应变化")
	}
	page2, err := second.Items(Query{Sort: SortName, Limit: 10, Cursor: page1.NextCursor})
	if err != nil {
		t.Fatalf("重建后旧游标应可用: %v", err)
	}
	want := itemIDs(full.Items[10:20])
	if strings.Join(itemIDs(page2.Items), ",") != strings.Join(want, ",") {
		t.Fatalf("重建后续页结果错误: got=%v want=%v", itemIDs(page2.Items), want)
	}
}

func TestCursorAfterItemDeletion(t *testing.T) {
	items := testItems()
	people := testPeople()
	ix := Build(items, people)

	full, err := ix.Items(Query{Sort: SortName, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	fullIDs := itemIDs(full.Items)
	position := indexOf(fullIDs, "item-005")
	if position < 0 {
		t.Fatal("测试数据缺少 item-005")
	}

	page, err := ix.Items(Query{Sort: SortName, Limit: position + 1})
	if err != nil {
		t.Fatal(err)
	}
	if page.Items[len(page.Items)-1].ID != "item-005" {
		t.Fatalf("页尾期望 item-005，实际 %s", page.Items[len(page.Items)-1].ID)
	}
	cursor := page.NextCursor

	// item-105 与 item-005 共享排序键，删除 item-005 后游标仍应按键续页。
	withoutDeleted := removeItems(items, "item-005")
	rebuilt := Build(withoutDeleted, people)
	continued, err := rebuilt.Items(Query{Sort: SortName, Limit: 10, Cursor: cursor})
	if err != nil {
		t.Fatalf("条目删除后游标应可继续: %v", err)
	}
	wantIDs := removeValue(fullIDs, "item-005")[position : position+10]
	if strings.Join(itemIDs(continued.Items), ",") != strings.Join(wantIDs, ",") {
		t.Fatalf("删除后续页错误: got=%v want=%v", itemIDs(continued.Items), wantIDs)
	}
	if continued.Items[0].ID != "item-105" {
		t.Fatalf("删除后应从共享排序键的下一条继续，实际 %s", continued.Items[0].ID)
	}

	// 排序键本身消失时应判定游标失效。
	withoutKey := removeItems(items, "item-005", "item-105")
	invalid := Build(withoutKey, people)
	if _, err := invalid.Items(Query{Sort: SortName, Limit: 10, Cursor: cursor}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("排序键消失时期望 ErrInvalidCursor，实际 %v", err)
	}
}

func TestInvalidCursor(t *testing.T) {
	ix := Build(testItems(), testPeople())

	invalidPayload, err := json.Marshal(cursorPayload{Sort: "bogus", Key: "title 000", ID: "item-000"})
	if err != nil {
		t.Fatal(err)
	}
	unknownKeyPayload, err := json.Marshal(cursorPayload{Sort: SortName, Key: "no such key", ID: "item-000"})
	if err != nil {
		t.Fatal(err)
	}

	for _, cursor := range []string{
		"%%%not-base64%%%",
		base64.StdEncoding.EncodeToString([]byte("{}")),
		base64.StdEncoding.EncodeToString(invalidPayload),
		base64.StdEncoding.EncodeToString(unknownKeyPayload),
	} {
		if _, err := ix.Items(Query{Cursor: cursor}); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("游标 %q 期望 ErrInvalidCursor，实际 %v", cursor, err)
		}
	}
}

func TestValues(t *testing.T) {
	ix := Build(testItems(), testPeople())

	genres := ix.Values("genres")
	if len(genres) != 3 {
		t.Fatalf("genres 取值数期望 3，实际 %d: %+v", len(genres), genres)
	}
	if genres[0].Value != "Action" || genres[0].Count != 200 {
		t.Fatalf("genres 首位错误: %+v", genres[0])
	}
	if genres[1].Value != "Drama" || genres[1].Count != 100 {
		t.Fatalf("genres 次位错误: %+v", genres[1])
	}
	if genres[2].Value != "Comedy" || genres[2].Count != 67 {
		t.Fatalf("genres 末位错误: %+v", genres[2])
	}

	tags := ix.Values("tags")
	if len(tags) != 2 || tags[0].Value != "tag-a" || tags[0].Count != 200 || tags[1].Value != "tag-b" || tags[1].Count != 67 {
		t.Fatalf("tags 聚合错误: %+v", tags)
	}

	studios := ix.Values("studios")
	if len(studios) != 3 {
		t.Fatalf("studios 取值数期望 3，实际 %+v", studios)
	}
	if studios[0].Value != "studio-x" || studios[0].Count != 100 {
		t.Fatalf("studios 首位错误: %+v", studios[0])
	}
	if studios[1].Value != "studio-y" || studios[1].Count != 100 {
		t.Fatalf("studios 次位错误（同数应按名称升序）: %+v", studios[1])
	}
	if studios[2].Value != "studio-z" || studios[2].Count != 20 {
		t.Fatalf("studios 末位错误: %+v", studios[2])
	}

	years := ix.Values("years")
	if len(years) != 16 {
		t.Fatalf("years 取值数期望 16，实际 %d", len(years))
	}
	total := 0
	for _, value := range years {
		total += value.Count
	}
	if total != 200 {
		t.Fatalf("years 计数总和期望 200，实际 %d", total)
	}
	if years[0].Count != 13 {
		t.Fatalf("years 首位计数期望 13，实际 %+v", years[0])
	}

	if got := ix.Values("unknown"); got != nil {
		t.Fatalf("未知维度应返回 nil，实际 %+v", got)
	}
}

func TestRelatedRanksSharedActors(t *testing.T) {
	rare := model.ItemPerson{PersonID: "rare", Name: "Rare", Type: model.RoleActor}
	common := model.ItemPerson{PersonID: "common", Name: "Common", Type: model.RoleActor}
	director := model.ItemPerson{PersonID: "g", Name: "G", Type: model.RoleDirector}
	guestDirector := model.ItemPerson{PersonID: "h", Name: "H", Type: model.RoleDirector}
	items := []model.Item{
		{ID: "a", Name: "A", People: []model.ItemPerson{rare, common, director}},
		{ID: "b", Name: "B", People: []model.ItemPerson{rare, common, director, guestDirector}},
		{ID: "c", Name: "C", People: []model.ItemPerson{rare}},
		{ID: "d", Name: "D", People: []model.ItemPerson{common}},
		{ID: "e", Name: "E", People: []model.ItemPerson{common}},
		{ID: "f", Name: "F", People: []model.ItemPerson{common}},
	}
	people := []model.Person{
		{ID: "rare", Name: "Rare"},
		{ID: "common", Name: "Common"},
		{ID: "g", Name: "G"},
		{ID: "h", Name: "H"},
	}
	ix := Build(items, people)

	related := ix.Related("a", 10)
	if related.Item.ID != "a" || len(related.People) != 3 {
		t.Fatalf("Related 基础信息错误: %+v", related)
	}
	if len(related.SimilarItems) != 2 {
		t.Fatalf("相似条目期望 2 条（锚点演员的作品），实际 %d: %v", len(related.SimilarItems), itemIDs(related.SimilarItems))
	}
	if related.SimilarItems[0].ID != "b" {
		t.Fatalf("共享演员最多的条目应排首位，实际 %s", related.SimilarItems[0].ID)
	}
	if related.SimilarItems[1].ID != "c" {
		t.Fatalf("相似条目次位期望 c，实际 %s", related.SimilarItems[1].ID)
	}
	for _, item := range related.SimilarItems {
		if item.ID == "d" || item.ID == "e" || item.ID == "f" {
			t.Fatalf("只共享非锚点演员的条目不应进入候选: %s", item.ID)
		}
	}
	if len(related.SimilarPeople) == 0 || related.SimilarPeople[0].ID != "h" {
		t.Fatalf("相似人物应优先共同作品最多的人: %+v", related.SimilarPeople)
	}
}

func TestPersonQueries(t *testing.T) {
	items := testItems()
	people := testPeople()
	ix := Build(items, people)

	personItems := ix.PersonItems("p00", 500)
	want := idsWhere(items, func(item model.Item) bool { return containsPerson(item, "p00") })
	if len(personItems) != len(want) {
		t.Fatalf("PersonItems 数量期望 %d，实际 %d", len(want), len(personItems))
	}
	for _, item := range personItems {
		if !want[item.ID] {
			t.Fatalf("PersonItems 包含无关条目 %s", item.ID)
		}
	}
	for i := 1; i < len(personItems); i++ {
		previous, current := personItems[i-1], personItems[i]
		if previous.ProductionYear > current.ProductionYear {
			t.Fatalf("PersonItems 未按年份升序: %d > %d", previous.ProductionYear, current.ProductionYear)
		}
	}

	similar := ix.SimilarPeople("p00", 5)
	if len(similar) == 0 || len(similar) > 5 {
		t.Fatalf("SimilarPeople 数量异常: %d", len(similar))
	}
	for _, person := range similar {
		if person.ID == "p00" {
			t.Fatal("SimilarPeople 不应包含自身")
		}
	}

	full, err := ix.People(PeopleQuery{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	if full.Total != 20 || len(full.Items) != 20 {
		t.Fatalf("People 全量期望 20，实际 total=%d len=%d", full.Total, len(full.Items))
	}
	for i := 1; i < len(full.Items); i++ {
		if strings.ToLower(full.Items[i-1].Name) > strings.ToLower(full.Items[i].Name) {
			t.Fatalf("People 未按姓名升序: %+v", full.Items)
		}
	}

	var paged []string
	cursor := ""
	for pageIndex := 0; ; pageIndex++ {
		if pageIndex > 20 {
			t.Fatal("People 分页未结束")
		}
		page, err := ix.People(PeopleQuery{Limit: 3, Cursor: cursor})
		if err != nil {
			t.Fatalf("People 第 %d 页失败: %v", pageIndex, err)
		}
		if page.Total != 20 {
			t.Fatalf("People Total 期望 20，实际 %d", page.Total)
		}
		for _, person := range page.Items {
			paged = append(paged, person.ID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(unique(paged)) != 20 {
		t.Fatalf("People 分页重复或遗漏: %v", paged)
	}

	filtered, err := ix.People(PeopleQuery{Query: "Person 1", Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Total != 10 {
		t.Fatalf("People 关键词期望 10 人，实际 %d", filtered.Total)
	}
	libraryFiltered, err := ix.People(PeopleQuery{LibraryIDs: []string{"lib-a"}, Limit: 500})
	if err != nil || libraryFiltered.Total == 0 || libraryFiltered.Total >= 20 {
		t.Fatalf("People 媒体库过滤异常: total=%d err=%v", libraryFiltered.Total, err)
	}
	matched, err := ix.People(PeopleQuery{
		Limit: 500,
		Match: func(person *model.Person) bool { return person.ID == "p00" },
	})
	if err != nil || matched.Total != 1 || len(matched.Items) != 1 || matched.Items[0].ID != "p00" {
		t.Fatalf("People Match 过滤异常: %+v err=%v", matched, err)
	}
}

func TestPersonHasType(t *testing.T) {
	ix := Build([]model.Item{{
		ID: "item", Name: "Item", LibraryID: "lib", Type: model.TypeMovie,
		People: []model.ItemPerson{
			{PersonID: "actor", Name: "Actor", Type: model.RoleActor},
			{PersonID: "director", Name: "Director", Type: model.RoleDirector},
		},
	}}, []model.Person{{ID: "actor", Name: "Actor"}, {ID: "director", Name: "Director"}})
	if !ix.PersonHasType("actor", model.RoleActor) {
		t.Fatal("actor role not found")
	}
	if ix.PersonHasType("director", model.RoleActor) {
		t.Fatal("director incorrectly reported as actor")
	}
	if !ix.PersonHasType("director", model.RoleDirector) || !ix.PersonHasType("director", "director") {
		t.Fatal("director role not found")
	}
	if ix.PersonHasType("missing", model.RoleActor) {
		t.Fatal("missing person reported as actor")
	}
}

func TestIncomplete(t *testing.T) {
	items := testItems()
	ix := Build(items, testPeople())

	want := 0
	for _, item := range items {
		if len(model.MissingFields(item)) > 0 {
			want++
		}
	}
	got := ix.Incomplete(0)
	if len(got) != want {
		t.Fatalf("Incomplete 期望 %d，实际 %d", want, len(got))
	}
	for _, item := range got {
		if len(model.MissingFields(item)) == 0 {
			t.Fatalf("Incomplete 不应返回完整条目 %s", item.ID)
		}
	}
	if got[0].ID != "item-000" {
		t.Fatalf("缺失最多的条目应排首位，实际 %s", got[0].ID)
	}
	for i := 1; i < len(got); i++ {
		previous := len(model.MissingFields(got[i-1]))
		current := len(model.MissingFields(got[i]))
		if previous < current {
			t.Fatalf("Incomplete 未按缺失数量降序: %d < %d", previous, current)
		}
	}

	limited := ix.Incomplete(3)
	if len(limited) != 3 {
		t.Fatalf("Incomplete limit 未生效: %d", len(limited))
	}
}

func TestChanges(t *testing.T) {
	ix := Build(testItems(), testPeople())
	since := int64(1_700_000_150)

	changes := ix.Changes(since)
	if len(changes) != 49 {
		t.Fatalf("Changes 期望 49，实际 %d", len(changes))
	}
	if changes[0].ID != "item-151" || changes[len(changes)-1].ID != "item-199" {
		t.Fatalf("Changes 边界错误: first=%s last=%s", changes[0].ID, changes[len(changes)-1].ID)
	}
	for _, item := range changes {
		if item.UpdatedAt <= since {
			t.Fatalf("Changes 包含 since 之前的条目 %s", item.ID)
		}
	}
	for i := 1; i < len(changes); i++ {
		if changes[i-1].UpdatedAt > changes[i].UpdatedAt {
			t.Fatalf("Changes 未按 updated_at 升序")
		}
	}
}

func TestChangesRevisionAndLegacyInclusive(t *testing.T) {
	items := []model.Item{
		{ID: "same-a", Name: "A", UpdatedAt: 1_700_000_000, ChangeRevision: 10},
		{ID: "same-b", Name: "B", UpdatedAt: 1_700_000_000, ChangeRevision: 11},
	}
	ix := Build(items, nil)
	if got := ix.ChangesInclusive(1_700_000_000); len(got) != 2 {
		t.Fatalf("inclusive changes = %d, want 2", len(got))
	}
	got := ix.ChangesAfterRevision(10)
	if len(got) != 1 || got[0].ID != "same-b" {
		t.Fatalf("revision changes = %+v", got)
	}
	if latest := ix.LatestChangeRevision(); latest != 11 {
		t.Fatalf("latest revision = %d", latest)
	}
}

// itemIDs 提取条目 ID。
func itemIDs(items []model.Item) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

// assertItemOrder 比较查询结果与期望顺序。
func assertItemOrder(t *testing.T, ix *Index, query Query, want []string) {
	t.Helper()
	page, err := ix.Items(query)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if got := itemIDs(page.Items); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("排序结果不符\n got: %v\nwant: %v", got, want)
	}
}

// testNameKey 独立实现名称排序键，避免用被测实现验证自身。
func testNameKey(item model.Item) string {
	value := strings.TrimSpace(item.SortName)
	if value == "" {
		value = strings.TrimSpace(item.Name)
	}
	if value == "" {
		value = item.ID
	}
	return strings.ToLower(value)
}

// testAddedKey 独立解析加入时间排序键。
func testAddedKey(t *testing.T, item model.Item) int64 {
	t.Helper()
	if item.DateCreated != "" {
		parsed, err := time.Parse(time.RFC3339, item.DateCreated)
		if err != nil {
			t.Fatalf("测试数据日期无法解析: %v", err)
		}
		return parsed.Unix()
	}
	return item.UpdatedAt
}

// reverseStrings 原地反转字符串切片。
func reverseStrings(values []string) {
	for left, right := 0, len(values)-1; left < right; left, right = left+1, right-1 {
		values[left], values[right] = values[right], values[left]
	}
}

// unique 返回去重后的字符串切片。
func unique(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// indexOf 返回字符串在切片中的下标。
func indexOf(values []string, target string) int {
	for position, value := range values {
		if value == target {
			return position
		}
	}
	return -1
}

// removeItems 返回删除指定条目 ID 后的新切片。
func removeItems(items []model.Item, ids ...string) []model.Item {
	removed := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		removed[id] = struct{}{}
	}
	out := make([]model.Item, 0, len(items))
	for _, item := range items {
		if _, ok := removed[item.ID]; ok {
			continue
		}
		out = append(out, item)
	}
	return out
}

// removeValue 返回删除指定字符串后的新切片。
func removeValue(values []string, target string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == target {
			continue
		}
		out = append(out, value)
	}
	return out
}
