package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"unicode/utf8"

	awsevents "github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambdacontext"
	"github.com/aws/aws-sdk-go-v2/aws"
	awslambda "github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/cruxstack/github-ops-app/internal/app"
)

// jobKey is the key of the job in the event that runs a job started from
// Slack.
const jobKey = "github_ops_app_job"

// backend is what the Lambda handler needs from service.Service.
type backend interface {
	RunScheduled(ctx context.Context, action string) error
	RunJob(ctx context.Context, job app.Job) error
	Handler() http.Handler
}

type handler struct {
	svc    backend
	logger *slog.Logger
}

func newHandler(svc backend, logger *slog.Logger) *handler {
	return &handler{svc: svc, logger: logger}
}

// event holds the fields that tell the supported event types apart.
type event struct {
	Job            *app.Job `json:"github_ops_app_job"`
	HTTPMethod     string   `json:"httpMethod"`
	RawPath        string   `json:"rawPath"`
	RequestContext struct {
		HTTP struct {
			Method string `json:"method"`
		} `json:"http"`
	} `json:"requestContext"`
	DetailType string `json:"detail-type"`
	Source     string `json:"source"`
}

// scheduledDetail is the detail of an EventBridge event that runs a
// scheduled action.
type scheduledDetail struct {
	Action string `json:"action"`
}

// invoke handles one Lambda invocation.
func (h *handler) invoke(ctx context.Context, raw json.RawMessage) (any, error) {
	var e event
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("failed to decode lambda event: %w", err)
	}

	switch {
	case e.Job != nil:
		h.runJob(ctx, *e.Job)
		return nil, nil

	case e.HTTPMethod != "" && e.RawPath == "":
		var req awsevents.APIGatewayProxyRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("failed to decode api gateway rest api request: %w", err)
		}
		return toRESTResponse(h.serveHTTP(ctx, fromRESTRequest(req))), nil

	case e.RequestContext.HTTP.Method != "":
		var req awsevents.APIGatewayV2HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("failed to decode api gateway request: %w", err)
		}
		return h.serveHTTP(ctx, req), nil

	case e.DetailType != "":
		var evt awsevents.CloudWatchEvent
		if err := json.Unmarshal(raw, &evt); err != nil {
			return nil, fmt.Errorf("failed to decode eventbridge event: %w", err)
		}
		return nil, h.runScheduled(ctx, evt)

	default:
		return nil, errors.New("unsupported lambda event: expected an api gateway rest api (1.0) or http api (2.0) request, an eventbridge event, or a job")
	}
}

// runScheduled runs the action named in an EventBridge event's detail.
// EventBridge invocations are authorized by AWS, so no admin token is
// needed.
func (h *handler) runScheduled(ctx context.Context, evt awsevents.CloudWatchEvent) error {
	var detail scheduledDetail
	if err := json.Unmarshal(evt.Detail, &detail); err != nil || detail.Action == "" {
		return fmt.Errorf("eventbridge event %s has no action in its detail", evt.ID)
	}
	if err := h.svc.RunScheduled(ctx, detail.Action); err != nil {
		h.logger.ErrorContext(ctx, "scheduled action failed",
			"action", detail.Action,
			"event_id", evt.ID,
			"error", err.Error())
		return fmt.Errorf("scheduled action '%s' failed: %w", detail.Action, err)
	}
	return nil
}

// runJob runs a job started from Slack. A failure is logged, not returned:
// the job already told who asked, and lambda would retry it.
func (h *handler) runJob(ctx context.Context, job app.Job) {
	if err := h.svc.RunJob(ctx, job); err != nil {
		h.logger.ErrorContext(ctx, "job requested in slack failed",
			"action", job.Action,
			"slack_user", job.SlackUser,
			"error", err.Error())
	}
}

// invoker is the part of the Lambda API the dispatcher uses.
type invoker interface {
	Invoke(ctx context.Context, in *awslambda.InvokeInput, opts ...func(*awslambda.Options)) (*awslambda.InvokeOutput, error)
}

// newDispatcher returns an app.Dispatcher that runs each job in an
// asynchronous invocation of this function, since an invocation ends when
// it responds to Slack. client returns the Lambda client, which is created
// on first use.
func newDispatcher(client func(ctx context.Context) (invoker, error)) app.Dispatcher {
	return func(ctx context.Context, job app.Job) error {
		lc, ok := lambdacontext.FromContext(ctx)
		if !ok || lc.InvokedFunctionArn == "" {
			return errors.New("failed to dispatch job: not running in a lambda invocation")
		}
		c, err := client(ctx)
		if err != nil {
			return fmt.Errorf("failed to dispatch job '%s': %w", job.Action, err)
		}
		payload, err := json.Marshal(map[string]app.Job{jobKey: job})
		if err != nil {
			return fmt.Errorf("failed to encode job '%s': %w", job.Action, err)
		}
		_, err = c.Invoke(ctx, &awslambda.InvokeInput{
			// the invoked arn names the same version or alias
			FunctionName:   aws.String(lc.InvokedFunctionArn),
			InvocationType: lambdatypes.InvocationTypeEvent,
			Payload:        payload,
		})
		if err != nil {
			return fmt.Errorf("failed to invoke %s for job '%s': %w", lc.InvokedFunctionArn, job.Action, err)
		}
		return nil
	}
}

// serveHTTP passes an API Gateway HTTP API request through the HTTP
// handler. REST API requests are converted to one first.
func (h *handler) serveHTTP(ctx context.Context, e awsevents.APIGatewayV2HTTPRequest) awsevents.APIGatewayV2HTTPResponse {
	req, err := toHTTPRequest(ctx, e)
	if err != nil {
		h.logger.WarnContext(ctx, "invalid api gateway request", "error", err.Error())
		return awsevents.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Headers:    map[string]string{"Content-Type": "application/json"},
			Body:       `{"error":"invalid request"}`,
		}
	}
	rec := httptest.NewRecorder()
	h.svc.Handler().ServeHTTP(rec, req)
	return toAPIGatewayResponse(rec.Result(), rec.Body.Bytes())
}

// toHTTPRequest converts an API Gateway HTTP API request to an
// http.Request.
func toHTTPRequest(ctx context.Context, e awsevents.APIGatewayV2HTTPRequest) (*http.Request, error) {
	body := []byte(e.Body)
	if e.IsBase64Encoded {
		decoded, err := base64.StdEncoding.DecodeString(e.Body)
		if err != nil {
			return nil, fmt.Errorf("failed to decode base64 body: %w", err)
		}
		body = decoded
	}

	target := e.RawPath
	if target == "" {
		target = "/"
	}
	if e.RawQueryString != "" {
		target += "?" + e.RawQueryString
	}

	req, err := http.NewRequestWithContext(ctx, e.RequestContext.HTTP.Method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// api gateway joins the values of repeated headers with commas
	for name, value := range e.Headers {
		req.Header.Set(name, value)
	}
	if len(e.Cookies) > 0 {
		req.Header.Set("Cookie", strings.Join(e.Cookies, "; "))
	}
	req.Host = req.Header.Get("Host")
	if req.Host == "" {
		req.Host = e.RequestContext.DomainName
	}
	req.RemoteAddr = e.RequestContext.HTTP.SourceIP
	req.RequestURI = target
	return req, nil
}

// toAPIGatewayResponse converts an HTTP response to an API Gateway response.
func toAPIGatewayResponse(res *http.Response, body []byte) awsevents.APIGatewayV2HTTPResponse {
	out := awsevents.APIGatewayV2HTTPResponse{
		StatusCode: res.StatusCode,
		Headers:    make(map[string]string, len(res.Header)),
	}
	for name, values := range res.Header {
		if http.CanonicalHeaderKey(name) == "Set-Cookie" {
			out.Cookies = append(out.Cookies, values...)
			continue
		}
		out.Headers[name] = strings.Join(values, ", ")
	}
	if utf8.Valid(body) {
		out.Body = string(body)
	} else {
		out.Body = base64.StdEncoding.EncodeToString(body)
		out.IsBase64Encoded = true
	}
	return out
}
