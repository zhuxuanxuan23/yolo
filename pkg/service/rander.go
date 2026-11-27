package service

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
)

type Rander struct {
	ProjectName string
	ProjectPort int
	MySQLSlave  string
	verbose     bool
}

type RanderOption func(*Rander)

func WithVerbose(v bool) RanderOption {
	return func(r *Rander) {
		r.verbose = v
	}
}

func NewRander(projectName string, projectPort int, opts ...RanderOption) *Rander {
	r := &Rander{
		ProjectName: projectName,
		ProjectPort: projectPort,
		// MySQLSlave 从 dev.yaml 模板的 mysql.slave 字段推导，用于 xorm-reverse.yml 的 conn_str
		MySQLSlave: fmt.Sprintf("root:@tcp(127.0.0.1:3306)/%s?charset=utf8", projectName),
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

func (r *Rander) log(format string, args ...interface{}) {
	if r.verbose {
		fmt.Printf(format+"\n", args...)
	}
}

func (r *Rander) InitDir() error {
	dirs := []string{"cmd", "pkg", "etc", "script/mysql"}
	for _, dir := range dirs {
		curPath := filepath.Join(r.ProjectName, dir)
		if err := os.MkdirAll(curPath, os.ModePerm); err != nil {
			return ErrorWithCode(ErrCreateDir, fmt.Errorf("path: %s, error: %w", curPath, err))
		}
		r.log("create dir: %s", curPath)
	}
	return nil
}

func (r *Rander) InitPkg() error {
	command := fmt.Sprintf("cd %s/pkg && mkdir -p {config,controller,model,router,service,util/cm}", r.ProjectName)
	if err := exec.Command("/bin/bash", "-c", command).Run(); err != nil {
		return ErrorWithCode(ErrCreatePkg, err)
	}
	r.log("pkg init success")

	tplFS := GetTemplateFS()

	templates := []templateItem{
		{"cmd/server.go.tmpl", "cmd/server.go", false},
		{"config/dev.yaml.tmpl", "etc/dev.yaml", false},
		{"config/dev-all.yaml.tmpl", "etc/dev-all.yaml", false},
		{"config/config.go.tmpl", "pkg/config/config.go", false},
		{"config/log.go.tmpl", "pkg/config/log.go", false},
		{"config/define.go.tmpl", "pkg/config/define.go", false},
		{"service/service.go.tmpl", "pkg/service/service.go", false},
		{"controller/typedef.go.tmpl", "pkg/controller/typedef.go", false},
		{"controller/controller.go.tmpl", "pkg/controller/controller.go", false},
		{"router/url.go.tmpl", "pkg/router/url.go", false},
		{"router/middleware.go.tmpl", "pkg/router/middleware.go", false},
		{"util/cm/cm.go.tmpl", "pkg/util/cm/cm.go", false},
		{"model/base.go.tmpl", "pkg/model/base.go", false},
		{"makefile/Makefile.tmpl", "Makefile", false},
		{"gitignore/.gitignore.tmpl", ".gitignore", false},
		{"script/deploy.sh.tmpl", "script/deploy.sh", false},
		{"script/mysql/init.sql.tmpl", "script/mysql/init.sql", false},
		{"script/mysql/xorm-reverse.yml.tmpl", "script/mysql/xorm-reverse.yml", false},
		{"script/mysql/reverse.sh.tmpl", "script/mysql/reverse.sh", false},
		// goxorm.tmpl 是 xorm reverse 的代码生成模板，本身含模板语法，不能由 yolo 解析，仅原样复制并替换 <module_name>
		{"script/mysql/goxorm.tmpl", "script/mysql/goxorm.tmpl", true},
	}

	for _, item := range templates {
		if err := r.renderTemplate(tplFS, item.source, item.target, item.raw); err != nil {
			return err
		}
	}

	return nil
}

type templateItem struct {
	source string
	target string
	raw    bool
}

func (r *Rander) renderTemplate(tplFS fs.FS, source, target string, raw ...bool) error {
	tplContent, err := fs.ReadFile(tplFS, source)
	if err != nil {
		return ErrorWithCode(ErrReadTemplate, fmt.Errorf("template: %s, error: %w", source, err))
	}

	// raw 模板（如 goxorm.tmpl）含自身模板语法，不能由 yolo 解析，仅原样复制并替换占位符
	isRaw := len(raw) > 0 && raw[0]
	var rendered []byte
	if isRaw {
		rendered = []byte(strings.ReplaceAll(string(tplContent), "<module_name>", r.ProjectName))
	} else {
		rendered, err = r.GenerateFile(string(tplContent))
		if err != nil {
			return err
		}
	}

	targetFile := filepath.Join(r.ProjectName, target)
	if err := os.MkdirAll(filepath.Dir(targetFile), os.ModePerm); err != nil {
		return ErrorWithCode(ErrCreateDir, fmt.Errorf("path: %s, error: %w", filepath.Dir(targetFile), err))
	}
	if err := os.WriteFile(targetFile, rendered, 0644); err != nil {
		return ErrorWithCode(ErrWriteFile, fmt.Errorf("file: %s, error: %w", targetFile, err))
	}

	r.log("render: %s -> %s", source, target)
	return nil
}

func (r *Rander) GenerateFile(tpl string) ([]byte, error) {
	tmpl, err := template.New("yolo").Parse(tpl)
	if err != nil {
		return nil, ErrorWithCode(ErrParseTemplate, err)
	}

	var tplOutput bytes.Buffer
	if err := tmpl.Execute(&tplOutput, r); err != nil {
		return nil, ErrorWithCode(ErrRenderTemplate, err)
	}
	return tplOutput.Bytes(), nil
}

func (r *Rander) RunGoMod() error {
	command := fmt.Sprintf("cd %s && go mod init %s", r.ProjectName, r.ProjectName)
	if err := exec.Command("/bin/bash", "-c", command).Run(); err != nil {
		return ErrorWithCode(ErrGoMod, fmt.Errorf("go mod init failed: %w", err))
	}
	r.log("go mod init %s", r.ProjectName)

	// 固定 Go 版本为 1.22，确保生成的项目与规范一致
	command = fmt.Sprintf("cd %s && go mod edit -go=1.22", r.ProjectName)
	if err := exec.Command("/bin/bash", "-c", command).Run(); err != nil {
		return ErrorWithCode(ErrGoMod, fmt.Errorf("go mod edit -go=1.22 failed: %w", err))
	}
	r.log("go mod edit -go=1.22")

	// 固定核心依赖版本（兼容 Go 1.22），避免 go mod tidy 拉取要求更高 Go 版本的最新依赖
	depCmd := fmt.Sprintf(
		"cd %s && go get github.com/gin-gonic/gin@v1.9.1 github.com/gin-contrib/cors@v1.4.0 github.com/go-sql-driver/mysql@v1.7.1 xorm.io/xorm@v1.3.4 github.com/sirupsen/logrus@v1.9.3 github.com/golang-jwt/jwt/v4@v4.5.2 github.com/google/uuid@v1.6.0 gopkg.in/yaml.v2@v2.4.0",
		r.ProjectName,
	)
	if err := exec.Command("/bin/bash", "-c", depCmd).Run(); err != nil {
		return ErrorWithCode(ErrGoMod, fmt.Errorf("go get deps failed: %w", err))
	}
	r.log("go get core dependencies")

	command = fmt.Sprintf("cd %s && go mod tidy -go=1.22", r.ProjectName)
	if err := exec.Command("/bin/bash", "-c", command).Run(); err != nil {
		return ErrorWithCode(ErrGoMod, fmt.Errorf("go mod tidy -go=1.22 failed: %w", err))
	}
	r.log("go mod tidy -go=1.22")
	return nil
}
