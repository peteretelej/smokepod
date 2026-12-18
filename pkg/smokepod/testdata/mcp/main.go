// A stdio test peer. A fixture selects one protocol fault per case.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "sleep" {
		time.Sleep(time.Minute)
		return
	}
	if len(os.Args) != 1 || os.Getenv("LARGEFILE_BACKUP_DIR") != "" || os.Getenv("GITHUB_TOKEN") != "" {
		os.Exit(91)
	}
	modeBytes, err := os.ReadFile("mode")
	if err != nil && !os.IsNotExist(err) {
		must(err)
	}
	mode := string(modeBytes)
	home, err := os.UserHomeDir()
	must(err)
	marker := filepath.Join(home, "started")
	_, err = os.Stat(marker)
	restarted := err == nil
	must(os.WriteFile(marker, nil, 0600))
	in := bufio.NewReader(os.Stdin)
	checkPong := func(id string) {
		pong, err := in.ReadBytes('\n')
		must(err)
		var p struct {
			JSONRPC    string
			ID, Result json.RawMessage
		}
		must(json.Unmarshal(pong, &p))
		if p.JSONRPC != "2.0" || string(p.ID) != id || string(p.Result) != "{}" {
			os.Exit(98)
		}
	}
	var initialized, listed bool
	var previous json.RawMessage
	for {
		line, err := in.ReadBytes('\n')
		if err == io.EOF {
			if mode == "badexit" {
				os.Exit(7)
			}
			if mode == "hangexit" {
				time.Sleep(time.Minute)
			}
			return
		}
		must(err)
		var req struct {
			Version string `json:"jsonrpc"`
			ID      json.RawMessage
			Method  string
			Params  struct {
				ProtocolVersion, Name, Cursor string
				ClientInfo                    struct{ Name, Version string }
				Capabilities                  map[string]any
				Arguments                     json.RawMessage
			}
		}
		must(json.Unmarshal(line, &req))
		if req.Version != "2.0" {
			os.Exit(92)
		}
		reply := func(result string) { fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", req.ID, result) }
		switch req.Method {
		case "initialize":
			p := req.Params
			if p.ProtocolVersion != "2025-11-25" || p.Capabilities == nil || len(p.Capabilities) != 0 || p.ClientInfo.Name == "" || p.ClientInfo.Version == "" {
				os.Exit(93)
			}
			switch mode {
			case "init":
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"no"}}`+"\n", req.ID)
				continue
			case "version":
				reply(`{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"test","version":"1"}}`)
				continue
			case "capability":
				reply(`{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"test","version":"1"}}`)
				continue
			case "restart":
				if restarted {
					return
				}
			case "stderr":
				_, err = os.Stderr.Write(make([]byte, 1<<20))
				must(err)
			case "stderr-overflow":
				_, err = os.Stderr.Write(make([]byte, 9<<20))
				must(err)
			}
			reply(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"test","version":"1"}}`)
		case "notifications/initialized":
			if req.ID != nil {
				os.Exit(94)
			}
			initialized = true
			continue
		case "tools/list":
			if !initialized {
				os.Exit(95)
			}
			if req.Params.Cursor == "" {
				reply(`{"tools":[{"name":"other","inputSchema":{"type":"object"}}],"nextCursor":"next"}`)
				continue
			}
			switch mode {
			case "cycle":
				reply(`{"tools":[],"nextCursor":"next"}`)
			case "pages":
				reply(fmt.Sprintf(`{"tools":[],"nextCursor":"%sx"}`, req.Params.Cursor))
			case "duplicate-tool":
				reply(`{"tools":[{"name":"other","inputSchema":{"type":"object"}}]}`)
			case "missing-tool":
				reply(`{"tools":[]}`)
			default:
				if req.Params.Cursor != "next" {
					os.Exit(96)
				}
				listed = true
				reply(`{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}`)
			}
		case "tools/call":
			if !listed || req.Params.Name != "echo" || req.Params.Arguments == nil {
				os.Exit(97)
			}
			switch mode {
			case "drop", "block", "descendant":
				f, err := os.OpenFile("report", os.O_APPEND|os.O_WRONLY, 0600)
				must(err)
				_, err = f.WriteString("committed")
				must(err)
				must(f.Close())
				if mode == "drop" {
					return
				}
				if mode == "descendant" {
					path, err := os.Executable()
					must(err)
					child := exec.Command(path, "sleep")
					child.Stdout = os.Stdout
					must(child.Start())
					must(child.Process.Release())
					reply(`{"content":[]}`)
					return
				}
				time.Sleep(time.Minute)
			case "rpc":
				must(os.WriteFile("report", []byte("error"), 0600))
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32002,"message":"missing"}}`+"\n", req.ID)
			case "tool":
				must(os.WriteFile("report", []byte("error"), 0600))
				reply(`{"isError":true,"content":[{"type":"text","text":"refused"}]}`)
			case "string-id":
				fmt.Printf(`{"jsonrpc":"2.0","id":"%s","result":{"content":[]}}`+"\n", req.ID)
			case "wrong-id":
				fmt.Printf(`{"jsonrpc":"2.0","id":-1,"result":{"content":[]}}` + "\n")
			case "stale":
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}`+"\n", previous)
			case "double":
				reply(`{"content":[]}`)
				reply(`{"content":[]}`)
			case "duplicate":
				reply(`{"content":[],"\u0063ontent":[]}`)
			case "both":
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[]},"error":{"message":"bad","code":4}}`+"\n", req.ID)
			case "badreq":
				fmt.Println(`{"jsonrpc":"2.0","method":"roots/list","id":1}`)
			case "baderror":
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"error":{"code":"-32002","message":"bad"}}`+"\n", req.ID)
			case "badnotify":
				fmt.Println(`{"jsonrpc":"2.0","method":"notifications/message","params":null}`)
				reply(`{"content":[]}`)
			case "emptylog":
				fmt.Println(`{"jsonrpc":"2.0","method":"notifications/message","params":{}}`)
				reply(`{"content":[]}`)
			case "last-ping", "split-ping":
				frames := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}
{"jsonrpc":"2.0","method":"ping","id":42`, req.ID)
				if mode == "split-ping" {
					fmt.Print(frames)
					time.Sleep(100 * time.Millisecond)
					fmt.Println("}")
				} else {
					fmt.Println(frames + "}")
				}
				checkPong("42")
			case "split":
				if len(req.Params.Arguments) == 2 {
					fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}
{"jsonrpc":"2.0","method":`, req.ID)
				} else {
					fmt.Println(`"notifications/tools/list_changed"}`)
					reply(`{"content":[]}`)
				}
			case "reply-partial", "reply-stall":
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}
{"jsonrpc":`, req.ID)
				if mode == "reply-stall" {
					time.Sleep(time.Minute)
				}
				return
			case "reply-overflow":
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}
{"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info","data":"%s"}}
`, req.ID, strings.Repeat("a", 1024))
			case "pressure":
				reply(`{"content":[]}`)
				if len(req.Params.Arguments) == 2 {
					fmt.Printf(`{"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info","data":"%s"}}`+"\n", strings.Repeat("a", 512<<10))
				}
			case "large-ping":
				for _, id := range []string{"9223372036854775808", `"9223372036854775808"`} {
					fmt.Printf(`{"jsonrpc":"2.0","method":"ping","id":%s}`+"\n", id)
					checkPong(id)
				}
				reply(`{"content":[]}`)
			case "malformed":
				fmt.Println(`{"bad":`)
			case "partial":
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}`, req.ID)
				return
			case "empty":
				reply(`{}`)
			case "nonbool":
				reply(`{"content":[],"isError":null}`)
			case "invalid-utf8":
				reply("{\"content\":[],\"key\":\"\xff\"}")
			case "badcontent":
				reply(`{"content":[{"type":"text","text":1}]}`)
			case "badmeta":
				reply(`{"content":[{"type":"text","text":"id","_meta":7}]}`)
			case "badannotations":
				reply(`{"content":[{"type":"text","text":"id","annotations":false}]}`)
			case "badpriority":
				reply(`{"content":[{"type":"text","text":"id","annotations":{"priority":1.0000000000000001}}]}`)
			case "oversized":
				reply(fmt.Sprintf(`{"content":[],"x":"%s"}`, strings.Repeat("a", 1<<20)))
			case "chatter":
				for range 260 {
					fmt.Println(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`)
				}
			case "hardlink":
				must(os.Link("report", "alias"))
				reply(`{"content":[]}`)
			case "huge-capture":
				reply(fmt.Sprintf(`{"content":[{"type":"text","text":"%s"}]}`, strings.Repeat("a", 120<<10)))
			default:
				fmt.Println(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`)
				for _, id := range []string{string(req.ID), `"from-server"`} {
					fmt.Printf(`{"jsonrpc":"2.0","method":"ping","id":%s}`+"\n", id)
					checkPong(id)
				}
				reply(fmt.Sprintf(`{"content":[{"type":"text","text":"id=abc id=def"}],"structuredContent":%s,"restarted":%t,"token":{"ref":"token"},"null":null}`, req.Params.Arguments, restarted))
			}
		default:
			os.Exit(99)
		}
		previous = req.ID
	}
}
