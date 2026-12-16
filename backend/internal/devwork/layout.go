package devwork

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
)

// 本文件是“开发资料按类别管理”（docs/design/27 第 2 节）。开发资料分两层：
//
//	开发资料/                     ← 根文件夹（Layout.Root），在环境库或通用库里（Layout.Library）
//	  01-概要设计/                ← 类别文件夹（Layout.Categories，名字和顺序每个项目可以改）
//	    网络概要设计.md            ← 项目的现状：一篇一篇文档，每次改动出一个新版本，不复制
//	    架构概要设计.md
//	  02-详细设计/
//	  03-参数表/
//	    网络参数表                 ← 知识库里是 Markdown 表格，导出给 Git 时是 .yaml
//
// 开发单只记“一次改动”：需求、审阅过程、改了哪几篇。每个阶段选好合并到哪个类别的哪一篇（已有的，或者新建一篇），
// 起草时 Agent 拿那篇文档的现状在上面改；全部定稿后合并（publish.go）：每篇出一个新版本，
// 版本说明都写“开发单 #N「名称」”，所以一张开发单正好对应一次 Git 提交（导出 zip 覆盖到仓库里提交）。
// 参考 OpenSpec 的 specs/（现状）+ changes/（改动）。

// 开发资料放在哪个库（Layout.Library）。
const (
	LibraryEnvironment = "environment" // 开发单所在环境的环境库（默认：各环境的现状各管各的）
	LibraryCommon      = "common"      // 项目通用库（所有环境共用一套；合并要能写通用库的角色）
)

// DefaultRoot 是开发资料根文件夹的默认名字。
const DefaultRoot = "开发资料"

const (
	maxCategories        = 12
	maxCategoryNameRunes = 50
)

// Category 是一个类别（知识库里的一个文件夹）。
type Category struct {
	// ID 不随改名变化：阶段记的是它，改类别名时知识库里的文件夹跟着改名，开发单不用动。
	ID   string `json:"id"`
	Name string `json:"name"` // 文件夹名，例如“01-概要设计”（数字前缀只是为了在文件夹里排好顺序）
	Kind string `json:"kind"` // doc 文档 / params 参数表：新开发单的阶段按它建，阶段只能合并进同种类的类别
}

// Layout 是一个项目的开发资料结构（表 dev_layouts）。没保存过时用 DefaultLayout。
type Layout struct {
	ProjectID  string     `gorm:"primaryKey" json:"project_id"`
	Root       string     `json:"root"`
	Library    string     `json:"library"`
	Categories []Category `gorm:"serializer:json" json:"categories"`
	UpdatedBy  string     `json:"updated_by"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	// Saved 表示项目保存过自己的结构（否则是默认的）
	Saved bool `gorm:"-" json:"saved"`
}

// TableName 指定表名。
func (Layout) TableName() string { return "dev_layouts" }

// DefaultLayout 是没保存过时的结构：概要设计、详细设计、参数表三类，放在各环境的环境库。
func DefaultLayout(projectID string) Layout {
	return Layout{ProjectID: projectID, Root: DefaultRoot, Library: LibraryEnvironment, Categories: []Category{
		{ID: "outline", Name: "01-概要设计", Kind: KindDoc},
		{ID: "detail", Name: "02-详细设计", Kind: KindDoc},
		{ID: "params", Name: "03-参数表", Kind: KindParams},
	}}
}

// category 按 id 找类别。
func (l *Layout) category(id string) *Category {
	for i := range l.Categories {
		if l.Categories[i].ID == id {
			return &l.Categories[i]
		}
	}
	return nil
}

// libraryFor 是开发单所在环境用的库：环境 ID（环境库），空字符串是通用库。
func (l *Layout) libraryFor(environment string) string {
	if l.Library == LibraryCommon {
		return ""
	}
	return environment
}

var namePrefix = regexp.MustCompile(`^\d+\s*[-_.、． ]\s*`)

// StageName 是类别对应的默认阶段名：去掉排序用的数字前缀（“01-概要设计” → “概要设计”）。
func (c Category) StageName() string {
	if name := namePrefix.ReplaceAllString(c.Name, ""); name != "" {
		return name
	}
	return c.Name
}

// GetLayout 读项目的开发资料结构，没保存过时返回默认的。
func (s *Service) GetLayout(ctx context.Context, projectID string) (*Layout, error) {
	return s.loadLayout(ctx, s.db, projectID)
}

func (s *Service) loadLayout(ctx context.Context, db *gorm.DB, projectID string) (*Layout, error) {
	var l Layout
	err := db.WithContext(ctx).Where("project_id = ?", projectID).First(&l).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		d := DefaultLayout(projectID)
		return &d, nil
	}
	if err != nil {
		return nil, err
	}
	l.Saved = true
	if l.Categories == nil {
		l.Categories = []Category{}
	}
	return &l, nil
}

// DefaultStages 是新开发单默认的阶段：每个类别一个（页面上可以增减）。
func (l *Layout) DefaultStages() []StageInput {
	out := make([]StageInput, 0, len(l.Categories))
	for _, c := range l.Categories {
		out = append(out, StageInput{Name: c.StageName(), Kind: c.Kind, Category: c.ID})
	}
	return out
}

// LayoutInput 是保存结构时填写的内容。类别的 ID 为空表示新加的类别。
type LayoutInput struct {
	Root       string     `json:"root"`
	Library    string     `json:"library"`
	Categories []Category `json:"categories"`
}

// LayoutResult 是保存结构的结果：Renamed 是知识库里跟着改名的文件夹，Warnings 是没能改名的（例如已经有同名文件夹）。
type LayoutResult struct {
	Layout   Layout   `json:"layout"`
	Renamed  []string `json:"renamed"`
	Warnings []string `json:"warnings"`
}

// SaveLayout 保存项目的开发资料结构（调用方要先检查角色：项目里各环境都受影响）。
// 根文件夹或类别改了名字时，知识库里已有的文件夹（每个库里的）跟着改名，里面的文档不动。
// 删掉的类别不会删文件夹和文档；还在用它的阶段合并前要重新选类别。
func (s *Service) SaveLayout(ctx context.Context, projectID string, in LayoutInput, by string) (*LayoutResult, error) {
	project, err := s.inventory.Project(projectID)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	old, err := s.loadLayout(ctx, s.db, projectID)
	if err != nil {
		return nil, err
	}
	next, err := cleanLayout(old, in)
	if err != nil {
		return nil, err
	}
	next.ProjectID, next.UpdatedBy, next.UpdatedAt = projectID, by, s.now()
	if !old.Saved {
		next.CreatedAt = next.UpdatedAt
	} else {
		next.CreatedAt = old.CreatedAt
	}
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "project_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"root", "library", "categories", "updated_by", "updated_at"}),
	}).Create(next).Error; err != nil {
		return nil, err
	}
	next.Saved = true
	res := &LayoutResult{Layout: *next, Renamed: []string{}, Warnings: []string{}}
	if s.knowledge != nil {
		libs := []string{""}
		for _, e := range project.Environments {
			libs = append(libs, e.ID)
		}
		for _, env := range libs {
			s.renameFolders(ctx, kbapi.Library{ProjectID: projectID, Environment: env}, old, next, res)
		}
	}
	return res, nil
}

// cleanLayout 校验填写的结构；新类别分配 ID。
func cleanLayout(old *Layout, in LayoutInput) (*Layout, error) {
	root := strings.TrimSpace(in.Root)
	if root == "" {
		root = DefaultRoot
	}
	if err := checkFolderName(root, "根文件夹"); err != nil {
		return nil, err
	}
	library := in.Library
	if library == "" {
		library = LibraryEnvironment
	}
	if library != LibraryEnvironment && library != LibraryCommon {
		return nil, fmt.Errorf("%w：放在哪个库只能是 environment（各环境的环境库）或 common（项目通用库）", ErrInvalid)
	}
	if len(in.Categories) == 0 || len(in.Categories) > maxCategories {
		return nil, fmt.Errorf("%w：类别至少 1 个、最多 %d 个", ErrInvalid, maxCategories)
	}
	used := map[string]bool{}
	for _, c := range old.Categories {
		used[c.ID] = true
	}
	for _, c := range in.Categories {
		used[c.ID] = true
	}
	seq := 1
	newID := func() string {
		for used[fmt.Sprintf("c%d", seq)] {
			seq++
		}
		id := fmt.Sprintf("c%d", seq)
		used[id] = true
		return id
	}
	out := &Layout{Root: root, Library: library}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, c := range in.Categories {
		c.Name = strings.TrimSpace(c.Name)
		if err := checkFolderName(c.Name, "类别名"); err != nil {
			return nil, err
		}
		if utf8.RuneCountInString(c.Name) > maxCategoryNameRunes {
			return nil, fmt.Errorf("%w：类别名最多 %d 个字", ErrInvalid, maxCategoryNameRunes)
		}
		if names[c.Name] {
			return nil, fmt.Errorf("%w：类别「%s」重复了", ErrInvalid, c.Name)
		}
		names[c.Name] = true
		if c.Kind != KindDoc && c.Kind != KindParams {
			return nil, fmt.Errorf("%w：类别「%s」的种类只能是文档 doc 或参数表 params", ErrInvalid, c.Name)
		}
		c.ID = strings.TrimSpace(c.ID)
		if c.ID == "" || ids[c.ID] {
			c.ID = newID()
		}
		if prev := old.category(c.ID); prev != nil && prev.Kind != c.Kind {
			return nil, fmt.Errorf("%w：类别「%s」已经在用，不能换种类；要放另一种资料请新加一个类别", ErrInvalid, c.Name)
		}
		ids[c.ID] = true
		out.Categories = append(out.Categories, c)
	}
	return out, nil
}

func checkFolderName(name, label string) error {
	switch {
	case name == "":
		return fmt.Errorf("%w：%s不能为空", ErrInvalid, label)
	case strings.ContainsAny(name, `/\`):
		return fmt.Errorf("%w：%s里不能有斜杠", ErrInvalid, label)
	case utf8.RuneCountInString(name) > 100:
		return fmt.Errorf("%w：%s最多 100 个字", ErrInvalid, label)
	}
	return nil
}

// renameFolders 让一个库里已有的开发资料文件夹跟上新的名字。
func (s *Service) renameFolders(ctx context.Context, lib kbapi.Library, old, next *Layout, res *LayoutResult) {
	folders, err := s.knowledge.ListFolders(ctx, lib)
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%s：读文件夹失败：%v", kbapi.LibraryLabel(lib.Environment), err))
		return
	}
	root := findFolder(folders, nil, old.Root)
	if root == nil {
		return // 这个库里还没有开发资料
	}
	label := kbapi.LibraryLabel(lib.Environment)
	// name 是新名字；from、to 是显示用的路径
	rename := func(f *kbapi.Folder, name, from, to string) {
		if _, err := s.knowledge.RenameFolder(ctx, f.ID, name); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s：文件夹「%s」没能改名成「%s」：%v", label, from, to, err))
			return
		}
		res.Renamed = append(res.Renamed, fmt.Sprintf("%s：%s → %s", label, from, to))
	}
	for _, c := range next.Categories {
		prev := old.category(c.ID)
		if prev == nil || prev.Name == c.Name {
			continue
		}
		if f := findFolder(folders, &root.ID, prev.Name); f != nil {
			rename(f, c.Name, old.Root+"/"+prev.Name, old.Root+"/"+c.Name)
		}
	}
	if old.Root != next.Root {
		rename(root, next.Root, old.Root, next.Root)
	}
}

// findFolder 在 parentID 下（为空是库的根目录）按名字找文件夹。
func findFolder(folders []kbapi.Folder, parentID *uint, name string) *kbapi.Folder {
	for i := range folders {
		f := &folders[i]
		if f.Name != name {
			continue
		}
		if parentID == nil && f.ParentID == nil || parentID != nil && f.ParentID != nil && *f.ParentID == *parentID {
			return f
		}
	}
	return nil
}

// ---- 按类别列出现有的开发资料 ----

// DevDoc 是开发资料里的一篇文档。
type DevDoc struct {
	ID        uint      `json:"id"`
	Title     string    `json:"title"`
	Version   int       `json:"version"`    // 当前版本号
	Note      string    `json:"note"`       // 最近一个版本的说明（合并的写“开发单 #N「名称」…”）
	UpdatedBy string    `json:"updated_by"` // 最近修改的人
	UpdatedAt time.Time `json:"updated_at"`
	File      string    `json:"file"` // 导出给 Git 时的路径：开发资料/01-概要设计/网络概要设计.md
}

// CategoryDocs 是一个类别和它的文档。
type CategoryDocs struct {
	Category
	FolderID  *uint    `json:"folder_id"` // 知识库里的文件夹，还没有时为空（第一次合并时建）
	Documents []DevDoc `json:"documents"`
}

// DevDocs 是一个环境看到的开发资料：结构、在哪个库、每个类别的文档。
type DevDocs struct {
	Layout       Layout         `json:"layout"`
	Environment  string         `json:"environment"` // 开发资料所在的库：环境 ID，空字符串是通用库
	RootFolderID *uint          `json:"root_folder_id"`
	Categories   []CategoryDocs `json:"categories"`
	// Other 是根文件夹下、不属于任何类别的文档（例如旧版开发单发布的、类别删掉以后留下的）
	Other []DevDoc `json:"other"`
}

// ListDevDocs 按类别列出一个环境看到的开发资料。
func (s *Service) ListDevDocs(ctx context.Context, scope inventory.Scope) (*DevDocs, error) {
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	layout, err := s.GetLayout(ctx, scope.ProjectID)
	if err != nil {
		return nil, err
	}
	out := &DevDocs{Layout: *layout, Environment: layout.libraryFor(scope.Environment), Categories: []CategoryDocs{}, Other: []DevDoc{}}
	for _, c := range layout.Categories {
		out.Categories = append(out.Categories, CategoryDocs{Category: c, Documents: []DevDoc{}})
	}
	if s.knowledge == nil {
		return out, nil
	}
	lib := kbapi.Library{ProjectID: scope.ProjectID, Environment: out.Environment}
	folders, err := s.knowledge.ListFolders(ctx, lib)
	if err != nil {
		return nil, err
	}
	root := findFolder(folders, nil, layout.Root)
	if root == nil {
		return out, nil
	}
	out.RootFolderID = &root.ID
	list := func(folderID uint, dir string, kind string) ([]DevDoc, error) {
		docs, err := s.knowledge.ListDocuments(ctx, kbapi.ListFilter{Library: lib, InFolder: true, FolderID: &folderID})
		if err != nil {
			return nil, err
		}
		items := make([]DevDoc, 0, len(docs))
		for _, d := range docs {
			item := DevDoc{ID: d.ID, Title: d.Title, Version: d.CurrentVersionNo, UpdatedBy: d.UpdatedBy, UpdatedAt: d.UpdatedAt,
				File: exportPath(dir, d.Title, kind)}
			if versions, err := s.knowledge.ListVersions(ctx, d.ID); err == nil && len(versions) > 0 {
				item.Version, item.Note = versions[0].VersionNo, versions[0].Note
			}
			items = append(items, item)
		}
		return items, nil
	}
	for i := range out.Categories {
		c := &out.Categories[i]
		f := findFolder(folders, &root.ID, c.Name)
		if f == nil {
			continue
		}
		c.FolderID = &f.ID
		if c.Documents, err = list(f.ID, layout.Root+"/"+c.Name, c.Kind); err != nil {
			return nil, err
		}
	}
	if out.Other, err = list(root.ID, layout.Root, KindDoc); err != nil {
		return nil, err
	}
	return out, nil
}

// exportPath 是一篇开发资料导出给 Git 时的路径：参数表是 .yaml，文档是 .md。
func exportPath(dir, title, kind string) string {
	ext := ".md"
	if kind == KindParams {
		ext = ".yaml"
	}
	if dir == "" {
		return safeFileName(title) + ext
	}
	return dir + "/" + safeFileName(title) + ext
}

var unsafeFileChars = strings.NewReplacer("/", "-", `\`, "-", ":", "-", "*", "-", "?", "-", `"`, "-", "<", "-", ">", "-", "|", "-")

// safeFileName 把标题变成能当文件名的样子（Windows 和 Git 都不出问题）。
func safeFileName(title string) string {
	name := strings.TrimSpace(unsafeFileChars.Replace(title))
	name = strings.TrimRight(name, ". ")
	if name == "" {
		name = "未命名"
	}
	return name
}

// ---- 导出给 Git ----

// ExportDevDocs 把一个环境看到的全部开发资料打成 zip（开发资料/类别/标题.md|.yaml）。
// 解压到 Git 仓库里覆盖，git status 看到的就是自上次导出以来的改动；每张开发单合并后导出一次、提交一次。
func (s *Service) ExportDevDocs(ctx context.Context, scope inventory.Scope) ([]byte, string, error) {
	docs, err := s.ListDevDocs(ctx, scope)
	if err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(d DevDoc, kind string) error {
		view, err := s.knowledge.GetDocument(ctx, d.ID)
		if err != nil || view.Version == nil {
			return nil // 刚被删掉：跳过
		}
		content := view.Version.Content
		if kind != KindDoc { // 参数表；根文件夹里的（kind 为空）看内容是不是参数表
			base := strings.TrimSuffix(strings.TrimSuffix(d.File, ".yaml"), ".md")
			if y, ok := paramsYAML(view.Title, content); ok {
				content, d.File = y, base+".yaml"
			} else {
				d.File = base + ".md" // 不是参数表格式（例如被人改成了文字）：原样导出
			}
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: d.File, Method: zip.Deflate, Modified: d.UpdatedAt, Flags: 0x800})
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}
	for _, c := range docs.Categories {
		for _, d := range c.Documents {
			if err := add(d, c.Kind); err != nil {
				return nil, "", err
			}
		}
	}
	for _, d := range docs.Other {
		if err := add(d, ""); err != nil {
			return nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, "", err
	}
	name := fmt.Sprintf("dev-docs-%s-%s.zip", scope.ProjectID, scope.Environment)
	if docs.Environment == "" {
		name = fmt.Sprintf("dev-docs-%s.zip", scope.ProjectID)
	}
	return buf.Bytes(), name, nil
}

// paramRowYAML 是导出的参数表 YAML 里的一行。
type paramRowYAML struct {
	Category string `yaml:"category,omitempty"`
	Name     string `yaml:"name"`
	Value    string `yaml:"value"`
	Source   string `yaml:"source,omitempty"`
	Note     string `yaml:"note,omitempty"`
}

// paramsYAML 把知识库里的参数表（Markdown 表格）转成 YAML。没有参数表时返回 false。
func paramsYAML(title, markdown string) (string, bool) {
	rows := ParseParamTable(markdown)
	if len(rows) == 0 {
		return "", false
	}
	doc := struct {
		Title  string         `yaml:"title"`
		Params []paramRowYAML `yaml:"params"`
	}{Title: title}
	for _, r := range rows {
		doc.Params = append(doc.Params, paramRowYAML{Category: r.Category, Name: r.Name, Value: r.Value, Source: r.Source, Note: r.Note})
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return "", false
	}
	header := "# 由 SimpleOps 运维开发助手从知识库导出。出处：[E编号] 是起草时的查询（见知识库里这篇文档的来源一节），\n" +
		"# 需求 = 开发单的需求说明，阶段N = 同一张开发单第 N 个阶段的定稿，现状 = 合并前就有的值，待确认 = 还没有依据。\n"
	return header + string(out), true
}

// ---- 阶段合并到哪一篇 ----

const maxTargetNameRunes = 190

// checkTargets 校验每个阶段合并到哪一篇：类别要在结构里、种类相同；已有文档要属于这个项目、在开发资料所在的库里；
// 两个阶段不能合并到同一篇。返回整理好的阶段（选了已有文档的，TargetName 换成文档现在的标题）。
func (s *Service) checkTargets(ctx context.Context, w *Work, layout *Layout, inputs []StageInput) ([]StageInput, error) {
	out := make([]StageInput, len(inputs))
	seen := map[string]string{}
	lib := layout.libraryFor(w.Environment)
	for i, si := range inputs {
		name := strings.TrimSpace(si.Name)
		si.Category, si.TargetName = strings.TrimSpace(si.Category), strings.TrimSpace(si.TargetName)
		if si.Category != "" {
			c := layout.category(si.Category)
			if c == nil {
				return nil, fmt.Errorf("%w：阶段「%s」选的类别已经不在开发资料的类别里了，请重新选", ErrInvalid, name)
			}
			if si.Kind != "" && c.Kind != si.Kind {
				return nil, fmt.Errorf("%w：类别「%s」放的是%s，阶段「%s」是%s，请换一个类别", ErrInvalid, c.Name, kindNoun(c.Kind), name, kindNoun(si.Kind))
			}
		}
		if utf8.RuneCountInString(si.TargetName) > maxTargetNameRunes {
			return nil, fmt.Errorf("%w：阶段「%s」新文档的标题最多 %d 个字", ErrInvalid, name, maxTargetNameRunes)
		}
		key := ""
		switch {
		case si.TargetDocID != nil:
			if s.knowledge == nil {
				return nil, fmt.Errorf("%w：没有知识库，不能选已有文档", ErrInvalid)
			}
			doc, err := s.knowledge.GetDocument(ctx, *si.TargetDocID)
			if err != nil {
				return nil, fmt.Errorf("%w：阶段「%s」要合并到的文档 #%d 不存在或已删除", ErrInvalid, name, *si.TargetDocID)
			}
			if doc.ProjectID != w.ProjectID {
				return nil, fmt.Errorf("%w：文档 #%d 不属于这个项目", ErrInvalid, *si.TargetDocID)
			}
			if doc.Environment != lib {
				return nil, fmt.Errorf("%w：文档「%s」在%s里，这个项目的开发资料放在%s里", ErrInvalid, doc.Title,
					kbapi.LibraryLabel(doc.Environment), kbapi.LibraryLabel(lib))
			}
			si.TargetName = doc.Title
			key = fmt.Sprintf("doc:%d", *si.TargetDocID)
		case si.Category != "":
			key = "new:" + si.Category + "/" + newDocTitle(w, si.TargetName)
		}
		if key != "" {
			if prev, dup := seen[key]; dup {
				return nil, fmt.Errorf("%w：阶段「%s」和「%s」合并到了同一篇文档，请给其中一个换一篇", ErrInvalid, prev, name)
			}
			seen[key] = name
		}
		out[i] = si
	}
	return out, nil
}

// newDocTitle 是新建的开发资料的标题：没填时用开发单名称（类别文件夹已经说明了是哪一类）。
func newDocTitle(w *Work, name string) string {
	if strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	return w.Name
}

// targetChanged 判断阶段合并到的文档是否换了（选了已有文档时，标题跟着文档变，不算换）。
func targetChanged(st *Stage, si StageInput) bool {
	switch {
	case st.Category != si.Category:
		return true
	case (st.TargetDocID == nil) != (si.TargetDocID == nil):
		return true
	case st.TargetDocID != nil:
		return *st.TargetDocID != *si.TargetDocID
	}
	return st.TargetName != si.TargetName
}

// targetPath 是阶段合并到的位置（显示用）：类别名和“开发资料/01-概要设计/网络概要设计”。
// 旧的开发单（没有类别）合并时照旧：更新上次发布的那篇，没有就放在根文件夹里，标题“开发单名称 · 阶段名”。
func targetPath(layout *Layout, w *Work, st *Stage) (string, string) {
	if st.Category == "" {
		if st.TargetDocID != nil || st.KBDocumentID != nil {
			return "", ""
		}
		return "", layout.Root + "/" + legacyTitle(w, st)
	}
	c := layout.category(st.Category)
	if c == nil {
		return "", ""
	}
	return c.Name, layout.Root + "/" + c.Name + "/" + newDocTitle(w, st.TargetName)
}

// legacyTitle 是没有类别的阶段新建文档时的标题（和早先发布进知识库的一样）。
func legacyTitle(w *Work, st *Stage) string {
	return truncateTitle(fmt.Sprintf("%s · %s", w.Name, st.Name))
}

func stageStatusText(status string) string {
	switch status {
	case StageFinal:
		return "已定稿"
	case StageDrafting:
		return "正在起草"
	case StageReview:
		return "待审阅"
	}
	return "未开始"
}

// nullableID 是写进 map 更新的可空编号（nil 写成 NULL）。
func nullableID(id *uint) any {
	if id == nil {
		return nil
	}
	return *id
}
