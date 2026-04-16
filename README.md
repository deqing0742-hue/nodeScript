# Node Process Manager

一个本地运行的 Go + HTML/Vue 单页工具，用来登记和管理 Node.js 脚本任务。

## 功能

- 添加本地 Node 脚本，支持配置工作目录和参数传递模式
- 运行脚本时填入 JSON 参数
- 查看历史任务并复用参数重新运行
- 收集标准输出和错误输出日志
- 支持同一脚本多实例并行运行
- 支持对长时间运行任务进行中断

## 参数模式

- `none`: 不传额外参数
- `json_string_arg`: 把完整 JSON 字符串作为第一个命令行参数传给脚本
- `key_value_flags`: 把 JSON 对象转换为 `--key value`
- `raw_json_stdin`: 把 JSON 内容写入脚本标准输入

## 启动

```bash
go run .
```

启动后访问：

```text
http://127.0.0.1:8080
```

## 示例脚本

仓库里提供了一个示例脚本：

```text
samples/demo-task.js
```

可以在页面里添加这个脚本，参数模式选择 `json_string_arg`，运行参数示例：

```json
{
  "keyword": "crawler",
  "pages": 8,
  "delay": 1200
}
```

## 数据目录

- `data/scripts.json`: 已登记脚本
- `data/tasks.json`: 历史任务
- `data/logs/*.log`: 每次执行的日志文件
