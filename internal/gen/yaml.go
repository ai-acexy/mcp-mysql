package gen

import (
	"bytes"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type profile struct {
	name        string
	databases   []string
	defaultDB   string
	permissions []string
	groups      []tableGroup
}

type tableGroup struct {
	database    string
	tables      []string
	permissions []string
}

// 用户提供的标识符一律按字符串编码，避免数字、日期或 YAML 特殊键被重解释。
func identifier(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: value}
}

func scalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func names(values []string) *yaml.Node {
	list := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, value := range values {
		list.Content = append(list.Content, identifier(value))
	}
	return list
}

func permissions(ops []string) *yaml.Node {
	// 空列表显式拒绝操作，省略该字段会恢复默认只读。
	list := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, op := range ops {
		list.Content = append(list.Content, scalar(strings.ToLower(op)))
	}
	return list
}

func encode(profiles []profile) ([]byte, error) {
	dbs := &yaml.Node{Kind: yaml.MappingNode}
	for _, p := range profiles {
		user := scalar("user")
		user.HeadComment = "# port: 3306"
		fields := []*yaml.Node{
			scalar("host"), scalar("db.invalid"),
			user, identifier("YOUR_USER"),
			scalar("password"), identifier("YOUR_PASSWORD"),
		}
		multi := len(p.databases) > 1
		if multi {
			fields = append(fields, scalar("database"), names(p.databases), scalar("defaultDatabase"), identifier(p.defaultDB))
		} else {
			fields = append(fields, scalar("database"), identifier(p.defaultDB))
		}
		fields = append(fields, scalar("permissions"), permissions(p.permissions))
		if len(p.groups) > 0 {
			groups := &yaml.Node{Kind: yaml.SequenceNode}
			for _, g := range p.groups {
				tables := names(g.tables)
				if multi {
					tables = &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{identifier(g.database), tables}}
				}
				groups.Content = append(groups.Content, &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
					scalar("permissions"), permissions(g.permissions), scalar("tables"), tables,
				}})
			}
			fields = append(fields, scalar("tablePermissions"), groups)
		}
		dbs.Content = append(dbs.Content, identifier(p.name), &yaml.Node{Kind: yaml.MappingNode, Content: fields})
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]*yaml.Node{"databases": dbs}); err != nil {
		return nil, err
	}
	return buf.Bytes(), enc.Close()
}

func createFile(path string, data []byte) error {
	// 预检之后文件可能已存在，创建时仍须独占。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
