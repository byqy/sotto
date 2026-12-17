package translate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"sotto/internal/config"
	"sotto/internal/keys"
	"sotto/internal/usermessage"
)

// OpenAI translates through any OpenAI-compatible chat completions API,
// which covers the many relays and local servers that speak the same
// schema: baseURL and model are the user's to choose.
type OpenAI struct {
	ID     string       // empty uses the built-in "openai" service
	Client *http.Client // nil: the shared client with connection/header timeouts
}

func (o OpenAI) Name() string {
	if o.ID != "" {
		return o.ID
	}
	return "openai"
}

func (o OpenAI) Available(k KeyStore, _ config.Settings) bool {
	return k.Get(keys.OpenAIKeyFor(o.Name())) != ""
}

func (o OpenAI) Translate(ctx context.Context, req Request, k KeyStore, cfg config.Settings) (Result, error) {
	return o.translate(ctx, req, k, cfg, false, nil)
}

func (o OpenAI) Stream(ctx context.Context, req Request, k KeyStore, cfg config.Settings, emit func(Result)) (Result, error) {
	return o.translate(ctx, req, k, cfg, true, emit)
}

func (o OpenAI) translate(ctx context.Context, req Request, k KeyStore, cfg config.Settings, stream bool, emit func(Result)) (Result, error) {
	serviceID := o.Name()
	opts := cfg.Services.OpenAIOptionsFor(serviceID)
	if opts == nil {
		return Result{}, ErrNotConfigured
	}
	label := cfg.Services.OpenAIName(serviceID)
	endpoint, err := opts.OpenAIChatEndpoint()
	if err != nil {
		return Result{}, usermessage.Explain(err, usermessage.Format(label, err))
	}
	key := k.Get(keys.OpenAIKeyFor(serviceID))
	if key == "" {
		return Result{}, ErrNotConfigured
	}
	chat, err := prepareChat(req, cfg, serviceID, label)
	if err != nil {
		return Result{}, err
	}
	model := opts.Model
	if model == "" {
		model = config.DefaultOpenAIModel
	}
	payload := map[string]any{
		"model":       model,
		"temperature": 0.1,
	}
	return chat.complete(ctx, o.Client, endpoint.String(), key, payload, stream, emit)
}

func (chat chatPrompt) complete(ctx context.Context, client *http.Client, endpoint, key string, payload map[string]any, stream bool, emit func(Result)) (Result, error) {
	payload["messages"] = chat.messages
	schema := chat.label
	if config.IsOpenAICompatibleID(chat.id) {
		schema = "OpenAI"
	}
	choice, err := requestChatCompletionWithSchema(ctx, client, endpoint, key, payload, chat.label, schema, stream, func(text string) {
		if emit != nil {
			emit(chat.result(text, true))
		}
	})
	return chat.result(choice.Message.Content, false), err
}

// Preserve formatting for whole-document tasks, including streamed code.
func (chat chatPrompt) result(text string, streaming bool) Result {
	if chat.mode == config.Translate {
		text = strings.TrimSpace(text)
		if config.IsOpenAICompatibleID(chat.id) || chat.id == "magpie" {
			// These providers sometimes wrap translations in quotes despite the prompt.
			text = strings.Trim(text, "\"'“”‘’")
		}
	}
	return Result{Service: chat.id, Mode: chat.mode, Text: text, Streaming: streaming}
}

type chatChoice struct {
	FinishReason string `json:"finish_reason"`
	Message      struct {
		Content string `json:"content"`
	} `json:"message"`
}

var defaultChatClient = newChatClient()

func newChatClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 10 * time.Second
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: transport}
}

const (
	invalidChatAddress = "服务地址格式有误，请检查服务设置"
	maxChatJSONBytes   = 1 << 20
	maxChatEventBytes  = 1 << 20
	maxChatTextBytes   = 1 << 20
)

// requestChatCompletion shares the wire protocol between independent services.
func requestChatCompletion(ctx context.Context, client *http.Client, endpoint, key string, payload map[string]any, service string, stream bool, emit func(string)) (choice chatChoice, resultErr error) {
	return requestChatCompletionWithSchema(ctx, client, endpoint, key, payload, service, service, stream, emit)
}

func requestChatCompletionWithSchema(ctx context.Context, client *http.Client, endpoint, key string, payload map[string]any, service, schema string, stream bool, emit func(string)) (choice chatChoice, resultErr error) {
	ctx, activity := newChatActivity(ctx)
	defer activity.stop()
	defer func() {
		if resultErr == nil {
			return
		}
		// Cancellation can race a clean body EOF; keep the request's actual
		// cause instead of misreporting that race as a broken stream.
		if ctx.Err() != nil && !errors.Is(context.Cause(ctx), errChatIdleTimeout) {
			resultErr = fmt.Errorf("%s：%w", service, ctx.Err())
		}
		var timeout net.Error
		if errors.Is(context.Cause(ctx), errChatIdleTimeout) ||
			(choice.Message.Content != "" && (errors.Is(resultErr, context.DeadlineExceeded) ||
				(errors.As(resultErr, &timeout) && timeout.Timeout()))) {
			resultErr = fmt.Errorf("%w: %w", ErrGenerationTimeout, resultErr)
		}
	}()
	if client == nil {
		client = defaultChatClient
	}
	payload["stream"] = stream
	data, err := json.Marshal(payload)
	if err != nil {
		return chatChoice{}, fmt.Errorf("%s：构造请求：%w", service, err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return chatChoice{}, usermessage.Explain(err, service+"："+invalidChatAddress)
	}
	// NewRequest accepts relative URLs, which cannot be sent by the HTTP client.
	if httpReq.URL.Hostname() == "" || (httpReq.URL.Scheme != "http" && httpReq.URL.Scheme != "https") {
		return chatChoice{}, fmt.Errorf("%s：%s", service, invalidChatAddress)
	}
	if key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	} else {
		httpReq.Header.Set("Accept", "application/json")
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return chatChoice{}, fmt.Errorf("%s：%w", service, err)
	}
	defer resp.Body.Close()
	// Receiving headers is not the first body byte: reasoning models may
	// acknowledge the request long before they start sending any events.
	activity.reset(chatFirstByteTimeout)
	if resp.StatusCode != http.StatusOK {
		var body []byte
		if key != "" {
			body, err = io.ReadAll(io.LimitReader(chatActivityReader{Reader: resp.Body, activity: activity}, maxChatErrorBytes))
			if err != nil {
				var timeout net.Error
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
					(errors.As(err, &timeout) && timeout.Timeout()) {
					return chatChoice{}, fmt.Errorf("%s：读取错误响应：%w", service, err)
				}
				// The status is still usable when the provider error body is incomplete.
				body = nil
			}
		}
		return chatChoice{}, chatResponseErrorWithSchema(service, schema, resp.StatusCode, key == "", body)
	}
	// Some compatible endpoints ignore stream and return a regular JSON body.
	// Sniff the body since relays may omit or mislabel the content type.
	// Bound retained events and text separately: repeated SSE metadata and
	// discarded reasoning must not consume the translation's size budget.
	reader := bufio.NewReader(chatActivityReader{Reader: resp.Body, activity: activity})
	for {
		b, err := reader.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return chatChoice{}, fmt.Errorf("%s：未返回译文", service)
			}
			return chatChoice{}, fmt.Errorf("%s：读取响应：%w", service, err)
		}
		if b != ' ' && b != '\n' && b != '\r' && b != '\t' {
			_ = reader.UnreadByte()
			break
		}
	}
	first, err := reader.Peek(1)
	if len(first) == 0 {
		if err == nil || errors.Is(err, io.EOF) {
			return chatChoice{}, fmt.Errorf("%s：未返回译文", service)
		}
		return chatChoice{}, fmt.Errorf("%s：读取响应：%w", service, err)
	}
	if first[0] == '{' {
		var out struct {
			Choices []chatChoice    `json:"choices"`
			Error   json.RawMessage `json:"error"`
			Code    json.RawMessage `json:"code"`
		}
		body, err := io.ReadAll(io.LimitReader(reader, maxChatJSONBytes+1))
		if err != nil {
			return chatChoice{}, fmt.Errorf("%s：读取响应：%w", service, err)
		}
		if len(body) > maxChatJSONBytes {
			return chatChoice{}, fmt.Errorf("%s：响应过大，请缩短原文后重试", service)
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return chatChoice{}, fmt.Errorf("%s：解析响应：%w", service, err)
		}
		if len(out.Error) > 0 && string(out.Error) != "null" {
			return chatChoice{}, chatResponseErrorWithSchema(service, schema, http.StatusOK, key == "", body)
		}
		if len(out.Choices) == 0 {
			// Some gateways use code 0 for success; only a non-zero code is an error.
			if code := strings.Trim(string(out.Code), `"`); code != "" && code != "null" && code != "0" {
				return chatChoice{}, chatResponseErrorWithSchema(service, schema, http.StatusOK, key == "", body)
			}
			return chatChoice{}, fmt.Errorf("%s：空响应", service)
		}
		return out.Choices[0], chatCompletionError(out.Choices[0], service)
	}
	return readChatStreamWithSchema(reader, service, schema, key == "", emit)
}

// Each callback is a cumulative snapshot, so Ready can restore a stream without
// replaying tokens. Only content from the first choice is translation text.
func readChatStream(reader io.Reader, service string, anonymous bool, emit func(string)) (chatChoice, error) {
	return readChatStreamWithSchema(reader, service, service, anonymous, emit)
}

func readChatStreamWithSchema(reader io.Reader, service, schema string, anonymous bool, emit func(string)) (chatChoice, error) {
	var choice chatChoice
	var text strings.Builder
	var data strings.Builder
	hasData := false
	consume := func() (bool, error) {
		if !hasData {
			return false, nil
		}
		payload := data.String()
		data.Reset()
		hasData = false
		if payload == "[DONE]" {
			return true, nil
		}
		var chunk struct {
			Choices []struct {
				Index int `json:"index"`
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return false, fmt.Errorf("%s：解析流式响应：%w", service, err)
		}
		if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
			return false, chatResponseErrorWithSchema(service, schema, http.StatusOK, anonymous, []byte(payload))
		}
		for _, part := range chunk.Choices {
			if part.Index != 0 {
				continue
			}
			if part.Delta.Content != "" {
				if len(part.Delta.Content) > maxChatTextBytes-text.Len() {
					return false, fmt.Errorf("%s：译文过长，请缩短原文后重试", service)
				}
				text.WriteString(part.Delta.Content)
				choice.Message.Content = text.String()
				if emit != nil {
					emit(choice.Message.Content)
				}
			}
			if part.FinishReason != "" {
				choice.FinishReason = part.FinishReason
			}
		}
		return false, nil
	}
	scanner := bufio.NewScanner(reader)
	// The scanner bounds individual lines; the builder also bounds multiline
	// events, including separators and empty data fields.
	scanner.Buffer(make([]byte, 4096), maxChatEventBytes+16)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			done, err := consume()
			if err != nil {
				return choice, err
			}
			if done {
				return choice, chatCompletionError(choice, service)
			}
		} else if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			separator := 0
			if hasData {
				separator = 1
			}
			if len(value) > maxChatEventBytes-data.Len()-separator {
				return choice, fmt.Errorf("%s：单条响应过大，请缩短原文后重试", service)
			}
			if hasData {
				data.WriteByte('\n')
			}
			data.WriteString(value)
			hasData = true
		}
	}
	if err := scanner.Err(); err != nil {
		if err == bufio.ErrTooLong {
			return choice, fmt.Errorf("%s：单条响应过大，请缩短原文后重试", service)
		}
		return choice, fmt.Errorf("%s：读取流式响应：%w", service, err)
	}
	// Accept a final event without a trailing blank line, but never silently
	// treat an interrupted stream as a complete translation.
	done, err := consume()
	if err != nil {
		return choice, err
	}
	if !done && choice.FinishReason == "" {
		return choice, fmt.Errorf("%s：连接中断，译文未完成，请重试", service)
	}
	return choice, chatCompletionError(choice, service)
}

func chatCompletionError(choice chatChoice, service string) error {
	switch choice.FinishReason {
	case "length":
		return fmt.Errorf("%s：译文被截断，请缩短原文后重试", service)
	case "content_filter":
		return fmt.Errorf("%s：译文被服务拦截，请修改原文后重试", service)
	case "", "stop":
	default:
		return fmt.Errorf("%s：未完成翻译，请重试", service)
	}
	if strings.TrimSpace(choice.Message.Content) == "" {
		return fmt.Errorf("%s：未返回译文", service)
	}
	return nil
}
