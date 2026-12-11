module github.com/4Nest/mp-plugin-hyrule-starter

go 1.27

require github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk v0.0.0

require gopkg.in/yaml.v3 v3.0.1 // indirect

// 仓库内模板联调使用本地路径替换；复制到独立插件仓库后，请移除下方 replace 并运行 `go get github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk@latest`。
replace github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk => ../../../../pkg/pluginsdk
