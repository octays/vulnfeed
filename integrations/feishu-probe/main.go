// Feishu long-connection probe. It does not persist or confirm receipts.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkcontact "github.com/larksuite/oapi-sdk-go/v3/service/contact/v3"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	"github.com/larksuite/oapi-sdk-go/v3/ws"
)

type bridgeSettings struct {
	AppID     string `json:"app_id"`
	AppSecret string `json:"app_secret"`
	Revision  int64  `json:"revision"`
}

func readBridgeApps(ctx context.Context, endpoint, token string) ([]bridgeSettings, error) {
	if !strings.HasSuffix(endpoint, "/card-action") {
		return nil, errors.New("bridge URL must end in /card-action")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(endpoint, "/card-action")+"/apps", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("applications request returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Apps []bridgeSettings `json:"apps"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result.Apps, nil
}

func forwardAction(ctx context.Context, endpoint, token string, event *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
	if event.EventV2Base == nil || event.EventV2Base.Header == nil || event.Event == nil {
		return nil, errors.New("incomplete event")
	}
	data, err := json.Marshal(map[string]any{"header": event.EventV2Base.Header, "event": event.Event})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("receipt service returned HTTP %d", resp.StatusCode)
	}
	result := &callback.CardActionTriggerResponse{}
	if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
		// HTTP 200 means the transaction committed; do not falsely report failure.
		log.Print("receipt saved but card response could not be decoded")
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "success", Content: "回执已提交"}}, nil
	}
	return result, nil
}

func forwardMessage(ctx context.Context, endpoint, token string, event *larkim.P2MessageReceiveV1) error {
	if event == nil || event.EventV2Base == nil || event.EventV2Base.Header == nil || event.Event == nil {
		return errors.New("incomplete message event")
	}
	data, err := json.Marshal(map[string]any{"header": event.EventV2Base.Header, "event": event.Event})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(endpoint, "/card-action")+"/message", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("message service returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func validBridgeURL(value string) bool {
	u, err := url.Parse(value)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

func sendTestCard(ctx context.Context, appID, appSecret, chatID string, form bool) error {
	client := &http.Client{Timeout: 10 * time.Second}
	post := func(url, token string, payload any, target any) error {
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("Feishu HTTP status %d", resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(target)
	}
	var auth struct {
		Code  int    `json:"code"`
		Token string `json:"tenant_access_token"`
	}
	if err := post("https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal", "", map[string]string{"app_id": appID, "app_secret": appSecret}, &auth); err != nil {
		return err
	}
	if auth.Code != 0 || auth.Token == "" {
		return fmt.Errorf("Feishu token request failed: code %d", auth.Code)
	}
	card := map[string]any{"schema": "2.0", "body": map[string]any{"elements": []any{
		map[string]any{"tag": "markdown", "content": "**长连接测试**：点击按钮仅验证连通性，不会提交回执。"},
		map[string]any{"tag": "button", "text": map[string]string{"tag": "plain_text", "content": "测试连接"}, "type": "primary", "behaviors": []any{map[string]any{"type": "callback", "value": map[string]string{"purpose": "connection_test"}}}},
	}}}
	if form {
		card = map[string]any{"schema": "2.0", "config": map[string]any{"update_multi": true}, "header": map[string]any{"title": map[string]string{"tag": "plain_text", "content": "测试：漏洞影响确认"}}, "body": map[string]any{"elements": []any{
			map[string]any{"tag": "markdown", "content": "**测试表单**\n仅验证交互，不会创建正式回执。"},
			map[string]any{"tag": "form", "name": "receipt", "elements": []any{
				map[string]any{"tag": "select_static", "name": "status", "placeholder": map[string]string{"tag": "plain_text", "content": "请选择影响状态"}, "required": true, "options": []any{
					map[string]any{"text": map[string]string{"tag": "plain_text", "content": "待排查"}, "value": "investigating"},
					map[string]any{"text": map[string]string{"tag": "plain_text", "content": "无影响"}, "value": "unaffected"},
					map[string]any{"text": map[string]string{"tag": "plain_text", "content": "有影响"}, "value": "affected"}}},
				map[string]any{"tag": "input", "name": "details", "placeholder": map[string]string{"tag": "plain_text", "content": "填写判断依据或影响范围"}, "required": true},
				map[string]any{"tag": "button", "name": "submit", "text": map[string]string{"tag": "plain_text", "content": "提交测试"}, "type": "primary", "form_action_type": "submit", "behaviors": []any{map[string]any{"type": "callback", "value": map[string]any{"task_id": 1, "version": 0}}}},
			}},
		}}}
	}
	encodedCard, err := json.Marshal(card)
	if err != nil {
		return err
	}
	var sent struct {
		Code int `json:"code"`
	}
	if err = post("https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type=chat_id", auth.Token, map[string]any{"receive_id": chatID, "msg_type": "interactive", "content": string(encodedCard)}, &sent); err != nil {
		return err
	}
	if sent.Code != 0 {
		return fmt.Errorf("Feishu message request failed: code %d", sent.Code)
	}
	return nil
}

// user-info mode mirrors the Rust receipt lookup: fetch one user's name and
// department ids with the app (tenant) token, then resolve every department
// name. Both department id formats are probed; the first one that returns
// department ids wins and is used for the department lookups.
func fetchUserInfo(ctx context.Context, appID, appSecret, openID string) error {
	client := lark.NewClient(appID, appSecret)
	for _, idType := range []string{"department_id", "open_department_id"} {
		name, departments, err := getUser(ctx, client, openID, idType)
		if err != nil {
			return err
		}
		log.Printf("[%s] user: open_id=%s name=%q department_ids=%v", idType, openID, name, departments)
		if len(departments) == 0 {
			continue
		}
		for i, deptID := range departments {
			if i >= 5 {
				log.Printf("... and %d more departments not shown", len(departments)-5)
				break
			}
			deptName, err := getDepartment(ctx, client, deptID, idType)
			if err != nil {
				log.Printf("[%s] department %s: %v", idType, deptID, err)
				continue
			}
			log.Printf("[%s] department #%d: id=%s name=%q", idType, i+1, deptID, deptName)
		}
		return nil
	}
	log.Print("no department ids visible in either format; the app's contact data scope does not cover this user's departments yet (check 通讯录权限范围 + publish)")
	return nil
}

func getUser(ctx context.Context, client *lark.Client, openID, idType string) (string, []string, error) {
	req := larkcontact.NewGetUserReqBuilder().
		UserId(openID).
		UserIdType("open_id").
		DepartmentIdType(idType).
		Build()
	resp, err := client.Contact.V3.User.Get(ctx, req)
	if err != nil {
		return "", nil, err
	}
	if !resp.Success() {
		return "", nil, fmt.Errorf("get user failed: logId=%s %s", resp.RequestId(), larkcore.Prettify(resp.CodeError))
	}
	name, departments := "", []string(nil)
	if u := resp.Data.User; u != nil {
		name = valueOrEmpty(u.Name)
		departments = u.DepartmentIds
	}
	return name, departments, nil
}

func getDepartment(ctx context.Context, client *lark.Client, deptID, idType string) (string, error) {
	req := larkcontact.NewGetDepartmentReqBuilder().
		DepartmentId(deptID).
		DepartmentIdType(idType).
		Build()
	resp, err := client.Contact.V3.Department.Get(ctx, req)
	if err != nil {
		return "", err
	}
	if !resp.Success() {
		return "", fmt.Errorf("get department failed: logId=%s %s", resp.RequestId(), larkcore.Prettify(resp.CodeError))
	}
	if resp.Data != nil && resp.Data.Department != nil {
		return valueOrEmpty(resp.Data.Department.Name), nil
	}
	return "", nil
}

func valueOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func main() {
	appID, appSecret := os.Getenv("FEISHU_APP_ID"), os.Getenv("FEISHU_APP_SECRET")
	bridge := len(os.Args) == 2 && os.Args[1] == "--bridge"
	if len(os.Args) == 3 && os.Args[1] == "--user-info" {
		if appID == "" || appSecret == "" {
			log.Fatal("FEISHU_APP_ID and FEISHU_APP_SECRET must be set")
		}
		if err := fetchUserInfo(context.Background(), appID, appSecret, os.Args[2]); err != nil {
			log.Fatal("user-info failed: ", err)
		}
		return
	}
	if !bridge && (appID == "" || appSecret == "") {
		log.Fatal("FEISHU_APP_ID and FEISHU_APP_SECRET must be set")
	}
	if len(os.Args) > 1 && !bridge {
		if len(os.Args) != 2 || (os.Args[1] != "--send-test-card" && os.Args[1] != "--send-form-test-card") {
			log.Fatal("usage: feishu-probe [--send-test-card|--send-form-test-card|--bridge]")
		}
		chatID := os.Getenv("FEISHU_CHAT_ID")
		if chatID == "" {
			log.Fatal("FEISHU_CHAT_ID must be set")
		}
		if err := sendTestCard(context.Background(), appID, appSecret, chatID, os.Args[1] == "--send-form-test-card"); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatal("test card failed: ", err)
		}
		log.Print("test card sent; start probe separately to receive its interaction")
		return
	}
	endpoint, token := os.Getenv("VULNFEED_FEISHU_BRIDGE_URL"), os.Getenv("VULNFEED_FEISHU_BRIDGE_TOKEN")
	if bridge && (!validBridgeURL(endpoint) || len(token) < 32) {
		log.Fatal("bridge requires an HTTPS (or loopback HTTP) URL and a bridge token of at least 32 bytes")
	}
	handler := dispatcher.NewEventDispatcher("", "").OnP2CardActionTrigger(func(ctx context.Context, e *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
		if e == nil || e.Event == nil || e.Event.Operator == nil || e.Event.Context == nil {
			return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: "测试回调数据不完整"}}, nil
		}
		if bridge {
			result, err := forwardAction(ctx, endpoint, token, e)
			if err != nil {
				log.Printf("receipt submission failed: %v", err)
				return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "error", Content: "回执未提交，请检查权限或稍后重试"}}, nil
			}
			return result, nil
		}
		// Avoid logging form contents, tokens, or credentials.
		log.Printf("card action received: operator=%s chat=%s message=%s", e.Event.Operator.OpenID, e.Event.Context.OpenChatID, e.Event.Context.OpenMessageID)
		if e.EventV2Base != nil && e.EventV2Base.Header != nil && e.Event.Action != nil {
			_, statusOK := e.Event.Action.FormValue["status"].(string)
			_, detailsOK := e.Event.Action.FormValue["details"].(string)
			_, taskOK := e.Event.Action.Value["task_id"]
			_, versionOK := e.Event.Action.Value["version"]
			log.Printf("form shape: tenant=%s status=%t details=%t task_id=%t version=%t", e.EventV2Base.Header.TenantKey, statusOK, detailsOK, taskOK, versionOK)
		}
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "info", Content: "连接测试成功，未提交正式回执"}}, nil
	}).OnP2MessageReceiveV1(func(ctx context.Context, e *larkim.P2MessageReceiveV1) error {
		if !bridge {
			return nil
		}
		if err := forwardMessage(ctx, endpoint, token, e); err != nil {
			log.Printf("message forwarding failed: %v", err)
			return err
		}
		return nil
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if bridge {
		log.Print("starting Feishu receipt bridge")
		type connection struct {
			revision int64
			cancel   context.CancelFunc
		}
		type stoppedConnection struct {
			app      string
			revision int64
		}
		connections := map[string]connection{}
		stopped := make(chan stoppedConnection, 100)
		defer func() {
			for _, c := range connections {
				c.cancel()
			}
		}()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			apps, err := readBridgeApps(ctx, endpoint, token)
			if err != nil {
				log.Printf("unable to load Feishu applications: %v", err)
			} else {
				seen := map[string]bool{}
				for _, settings := range apps {
					if settings.AppID == "" || settings.AppSecret == "" {
						continue
					}
					seen[settings.AppID] = true
					current, ok := connections[settings.AppID]
					if ok && current.revision == settings.Revision {
						continue
					}
					if ok {
						current.cancel()
					}
					child, cancel := context.WithCancel(ctx)
					connections[settings.AppID] = connection{settings.Revision, cancel}
					go func(appID, secret string, revision int64, child context.Context) {
						if err := ws.NewClient(appID, secret, ws.WithEventHandler(handler)).Start(child); err != nil && child.Err() == nil {
							log.Printf("Feishu connection stopped for %s: %v", appID, err)
						}
						if child.Err() == nil {
							select {
							case stopped <- stoppedConnection{appID, revision}:
							default:
							}
						}
					}(settings.AppID, settings.AppSecret, settings.Revision, child)
				}
				for app, c := range connections {
					if !seen[app] {
						c.cancel()
						delete(connections, app)
					}
				}
			}
			select {
			case <-ctx.Done():
				return
			case event := <-stopped:
				if c, ok := connections[event.app]; ok && c.revision == event.revision {
					c.cancel()
					delete(connections, event.app)
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			case <-ticker.C:
			}
		}

	} else {
		log.Print("starting Feishu long-connection probe; no receipts will be saved")
	}
	if err := ws.NewClient(appID, appSecret, ws.WithEventHandler(handler)).Start(ctx); err != nil && ctx.Err() == nil {
		log.Fatal("Feishu connection stopped: ", err)
	}
}
