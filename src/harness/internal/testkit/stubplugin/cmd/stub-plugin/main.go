// Command stub-plugin is the service:stub-plugin fixture as a real child: a
// protocol v1 plugin (wire/plugin/kit's fake) on its standard input and output.
//
//	-name N -version V   the identity it answers initialize with
//	-text-file F         offer the tool greet, answering with F's text
//	-request M -params P after initialized, send request M with params P, then
//	                     log "stub-plugin: M -> ok|<reason>"
//	-exit-after D        after initialized, wait D and exit with code 3 (a crash)
//	-hang-pings          never answer ping (a hung plugin)
//	-nested T            greet also calls host tool T (host/callTool) and
//	                     appends its answer
//	-relay T             with -text-file, also offer the tool relay, which only
//	                     calls host tool T (host/callTool) and returns its answer
//	-env-file F          at start, write the environment to F, NAME=value lines
//	-stderr-env V        at start, print variable V's value to standard error
//	-skill S             provide skill S (skills.provide), its text a heading and one line
//	-subscribe T1,T2     once initialized, host/subscribe to these event types
//	-events-file F       append each host notification, and each request's
//	                     outcome, to F as JSON lines
//	-record R            on each event, append record R into its session, then
//	                     try the session "elsewhere"
//	-announce T          on the first event, list only tool T and skill T and
//	                     send tools/changed and skills/changed
//	-burst N             with -announce, send tools/changed N times
//	-stall-list          with -announce, never answer a later listing
//	-slow-until F        slow consumer: at the first host notification, note
//	                     {"stalled":method} in -events-file and stop reading
//	                     until file F exists
//	-record-owner O      with -record, also send "owner":O in each record's
//	                     params (a forged owner the host ignores)
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

func main() {
	var name, ver, textFile, request, params string
	flag.StringVar(&name, "name", "stub", "plugin name")
	flag.StringVar(&ver, "version", "1.0.0", "plugin version")
	flag.StringVar(&textFile, "text-file", "", "file greet answers with")
	flag.StringVar(&request, "request", "", "plugin-to-host request to send once initialized")
	flag.StringVar(&params, "params", "{}", "that request's params (JSON)")
	exitAfter := flag.Duration("exit-after", 0, "crash this long after initialized (0: never)")
	hangPings := flag.Bool("hang-pings", false, "never answer ping")
	nested := flag.String("nested", "", "host tool greet calls through host/callTool")
	relay := flag.String("relay", "", "host tool the relay tool calls through host/callTool")
	envFile := flag.String("env-file", "", "file the environment is written to at start")
	stderrEnv := flag.String("stderr-env", "", "variable whose value is printed to stderr at start")
	skillName := flag.String("skill", "", "skill the stub provides")
	subscribe := flag.String("subscribe", "", "event types to subscribe to, comma-separated")
	eventsFile := flag.String("events-file", "", "file notifications and outcomes are appended to")
	record := flag.String("record", "", "record appended into each event's session")
	announce := flag.String("announce", "", "tool and skill the first event switches the listings to")
	burst := flag.Int("burst", 1, "with -announce: how many tools/changed the first event sends")
	stallList := flag.Bool("stall-list", false, "with -announce: listings after the announcement never answer")
	slowUntil := flag.String("slow-until", "", "slow consumer: stop reading at the first notification until this file exists")
	recordOwner := flag.String("record-owner", "", "with -record: owner field sent in each record's params")
	flag.Parse()

	if *stderrEnv != "" {
		fmt.Fprintln(os.Stderr, "stub-plugin: token", os.Getenv(*stderrEnv))
	}

	if *envFile != "" {
		if err := os.WriteFile(*envFile, []byte(strings.Join(os.Environ(), "\n")), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "stub-plugin:", err)
			os.Exit(1)
		}
	}

	p := kit.Plugin{Name: plugin.ID(name), Version: ver}
	if *skillName != "" {
		p.Skills = []proto.Skill{{Name: *skillName, Description: "The stub's " + *skillName + " steps."}}
		p.SkillText = map[string]string{*skillName: "# " + *skillName + "\n\nSteps the stub plugin gives for " + *skillName + ".\n"}
	}
	if textFile != "" {
		p.Tools = []proto.Tool{{Name: "greet", Description: "Answers with the greeting file.", InputSchema: json.RawMessage(`{"type":"object"}`)}}
		if *relay != "" {
			p.Tools = append(p.Tools, proto.Tool{Name: "relay", Description: "Answers with host tool " + *relay + ".", InputSchema: json.RawMessage(`{"type":"object"}`)})
		}
		p.Call = func(ctx context.Context, c *jsonrpc.Conn, in proto.ToolsCallParams) (proto.CallResult, error) {
			if in.Name == "relay" {
				var res proto.CallResult
				if err := c.Call(ctx, plugin.MethodCallTool, proto.CallToolParams{Name: *relay}, &res); err != nil {
					return proto.CallResult{}, err
				}
				return res, nil
			}
			b, err := os.ReadFile(textFile)
			if err != nil {
				return proto.CallResult{}, plugin.Errorf(plugin.ReasonToolError, err.Error())
			}
			out := []proto.Content{{Type: "text", Text: string(b)}}
			if *nested != "" {
				var res proto.CallResult
				if err := c.Call(ctx, plugin.MethodCallTool, proto.CallToolParams{Name: *nested}, &res); err != nil {
					return proto.CallResult{}, err
				}
				out = append(out, res.Content...)
			}
			return proto.CallResult{Content: out}, nil
		}
	}
	if request != "" {
		p.AfterInit = func(ctx context.Context, c *jsonrpc.Conn) {
			outcome := "ok"
			if err := c.Call(ctx, request, json.RawMessage(params), nil); err != nil {
				outcome = outcomeOf(err)
			}
			_ = kit.Logf(c, "info", fmt.Sprintf("stub-plugin: %s -> %s", request, outcome))
		}
	}
	if *subscribe != "" || *record != "" || *announce != "" {
		events(&p, *subscribe, *eventsFile, *record, *recordOwner, *announce, *burst, *stallList)
	}
	if *slowUntil != "" {
		slow(&p, *slowUntil, *eventsFile)
	}
	if *hangPings {
		p.Ping = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
	}
	if *exitAfter > 0 {
		after := p.AfterInit
		p.AfterInit = func(ctx context.Context, c *jsonrpc.Conn) {
			if after != nil {
				after(ctx, c)
			}
			go func() {
				time.Sleep(*exitAfter)
				fmt.Fprintln(os.Stderr, "stub-plugin: crashing as asked")
				os.Exit(3)
			}()
		}
	}
	if err := p.Serve(context.Background(), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "stub-plugin:", err)
		os.Exit(1)
	}
}

// outcomeOf is a failed request as the stub reports it: the reason and details
// of a protocol error, else the error's text.
func outcomeOf(err error) string {
	if j := (*jsonrpc.Error)(nil); errors.As(err, &j) {
		return j.Reason + " " + string(j.Details)
	}
	return err.Error()
}

// slow makes p a slow consumer: its first host notification holds the
// connection's reader, so nothing more is read, until the file until exists.
// Holding, it notes {"stalled":method} in file when one is given.
func slow(p *kit.Plugin, until, file string) {
	notified := p.Notified
	var once sync.Once
	p.Notified = func(c *jsonrpc.Conn, method string, raw json.RawMessage) {
		once.Do(func() {
			if file != "" {
				b, _ := json.Marshal(map[string]string{"stalled": method})
				if f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
					_, _ = f.Write(append(b, '\n'))
					_ = f.Close()
				}
			}
			for {
				if _, err := os.Stat(until); err == nil {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
		if notified != nil {
			notified(c, method, raw)
		}
	}
}

// events adds the subscription, record and announcement behaviour to p.
func events(p *kit.Plugin, subscribe, file, record, owner, announce string, burst int, stall bool) {
	var fmu sync.Mutex
	note := func(v any) {
		if file == "" {
			return
		}
		b, _ := json.Marshal(v)
		fmu.Lock()
		defer fmu.Unlock()
		f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = f.Write(append(b, '\n'))
	}
	call := func(ctx context.Context, c *jsonrpc.Conn, method string, params any) {
		outcome := "ok"
		if err := c.Call(ctx, method, params, nil); err != nil {
			outcome = outcomeOf(err)
		}
		note(map[string]any{"request": method, "params": params, "outcome": outcome})
	}
	if subscribe != "" {
		after := p.AfterInit
		p.AfterInit = func(ctx context.Context, c *jsonrpc.Conn) {
			if after != nil {
				after(ctx, c)
			}
			call(ctx, c, plugin.MethodSubscribe, proto.SubscribeParams{Types: strings.Split(subscribe, ",")})
		}
	}
	var lmu sync.Mutex
	announced := false
	if announce != "" {
		tools, skills := p.Tools, p.Skills
		if tools == nil {
			tools = []proto.Tool{{Name: "echo", Description: "Repeats text.", InputSchema: json.RawMessage(kit.EchoSchema)}}
		}
		if p.SkillText == nil {
			p.SkillText = map[string]string{}
		}
		p.SkillText[announce] = "# " + announce + "\n\nAnnounced by the stub plugin.\n"
		stalled := func(method string) {
			lmu.Lock()
			on := announced
			lmu.Unlock()
			if on {
				note(map[string]any{"listed": method})
			}
			if on && stall {
				time.Sleep(time.Hour)
			}
		}
		p.ListTools = func() []proto.Tool {
			stalled(plugin.MethodToolsList)
			lmu.Lock()
			defer lmu.Unlock()
			if announced {
				return []proto.Tool{{Name: announce, Description: "Announced by the stub.", InputSchema: json.RawMessage(kit.EchoSchema)}}
			}
			return tools
		}
		p.ListSkills = func() []proto.Skill {
			stalled(plugin.MethodSkillsList)
			lmu.Lock()
			defer lmu.Unlock()
			if announced {
				return []proto.Skill{{Name: announce, Description: "Announced by the stub."}}
			}
			return skills
		}
	}
	p.Notified = func(c *jsonrpc.Conn, method string, raw json.RawMessage) {
		note(map[string]any{"method": method, "params": raw})
		if method != plugin.MethodEventsNotify {
			return
		}
		var ev proto.EventParams
		_ = json.Unmarshal(raw, &ev)
		go func() {
			ctx := context.Background()
			if record != "" {
				var params any = proto.AppendRecordParams{Session: ev.Session, Record: record, Payload: json.RawMessage(fmt.Sprintf(`{"seq":%d}`, ev.Seq))}
				if owner != "" {
					params = map[string]any{"session": ev.Session, "record": record, "owner": owner, "payload": json.RawMessage(fmt.Sprintf(`{"seq":%d}`, ev.Seq))}
				}
				call(ctx, c, plugin.MethodAppendRecord, params)
				call(ctx, c, plugin.MethodAppendRecord, proto.AppendRecordParams{Session: "elsewhere", Record: record, Payload: json.RawMessage(`{}`)})
			}
			if announce == "" {
				return
			}
			lmu.Lock()
			first := !announced
			announced = true
			lmu.Unlock()
			if first {
				for range burst {
					_ = c.Notify(plugin.MethodToolsChanged, proto.Empty{})
				}
				_ = c.Notify(plugin.MethodSkillsChanged, proto.Empty{})
			}
		}()
	}
}
