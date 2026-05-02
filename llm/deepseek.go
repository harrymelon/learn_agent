package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"learn_agent/agent"
)

const deepSeekModel = "deepseek-v4-flash"
const deepSeekChatCompletionURL = "https://api.deepseek.com/chat/completions"

type DeepSeekClient struct {
	model    string
	endpoint string
}

type deepSeekRequest struct {
	Model    string          `json:"model"`
	Messages []agent.Message `json:"messages"`
	Tools    []agent.Tool    `json:"tools,omitempty"`
}

type deepSeekResponse struct {
	Choices []struct {
		Message agent.Message `json:"message"`
	} `json:"choices"`
}

func NewDeepSeekClient() *DeepSeekClient {
	return &DeepSeekClient{
		model:    deepSeekModel,
		endpoint: deepSeekChatCompletionURL,
	}
}

func (c *DeepSeekClient) ModelName() string {
	return c.model
}

func (c *DeepSeekClient) Endpoint() string {
	return c.endpoint
}

func (c *DeepSeekClient) Chat(messages []agent.Message, tools map[string]agent.Tool) (agent.Message, error) {
	apiKey := os.Getenv("DEEPSEEK_API_KEY")
	if apiKey == "" {
		return agent.Message{}, fmt.Errorf("缺少环境变量 DEEPSEEK_API_KEY")
	}

	body, err := json.Marshal(deepSeekRequest{
		Model:    c.model,
		Messages: messages,
		Tools:    toolsForLLM(tools),
	})
	if err != nil {
		return agent.Message{}, err
	}

	req, err := http.NewRequest("POST", c.endpoint, bytes.NewReader(body))
	if err != nil {
		return agent.Message{}, err
	}

	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return agent.Message{}, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return agent.Message{}, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return agent.Message{}, fmt.Errorf("DeepSeek 请求失败，状态码: %d，响应: %s", resp.StatusCode, string(respBody))
	}

	var parsed deepSeekResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return agent.Message{}, err
	}

	if len(parsed.Choices) == 0 {
		return agent.Message{}, fmt.Errorf("DeepSeek 没有返回 choices")
	}

	return parsed.Choices[0].Message, nil
}

func toolsForLLM(tools map[string]agent.Tool) []agent.Tool {
	result := make([]agent.Tool, 0, len(tools))
	for _, tool := range tools {
		result = append(result, tool)
	}
	return result
}
