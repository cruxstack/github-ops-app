package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"testing"

	awsevents "github.com/aws/aws-lambda-go/events"
)

var pngBytes = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

func TestFromRESTRequest(t *testing.T) {
	tests := []struct {
		name  string
		in    awsevents.APIGatewayProxyRequest
		check func(t *testing.T, got awsevents.APIGatewayV2HTTPRequest)
	}{
		{
			name: "cookies move out of the headers",
			in: awsevents.APIGatewayProxyRequest{
				HTTPMethod: "GET",
				MultiValueHeaders: map[string][]string{
					"Cookie": {"a=1; b=2", " c=3 "},
					"Host":   {"ops.example.com"},
				},
			},
			check: func(t *testing.T, got awsevents.APIGatewayV2HTTPRequest) {
				if !slices.Equal(got.Cookies, []string{"a=1", "b=2", "c=3"}) {
					t.Errorf("cookies = %q", got.Cookies)
				}
				if _, ok := got.Headers["cookie"]; ok || got.Headers["host"] != "ops.example.com" {
					t.Errorf("headers = %v", got.Headers)
				}
			},
		},
		{
			name: "headers are lower-cased and repeated values joined",
			in: awsevents.APIGatewayProxyRequest{
				HTTPMethod: "GET",
				Headers:    map[string]string{"X-Multi": "b"},
				MultiValueHeaders: map[string][]string{
					"X-Multi":        {"a", "b"},
					"X-GitHub-Event": {"ping"},
				},
			},
			check: func(t *testing.T, got awsevents.APIGatewayV2HTTPRequest) {
				want := map[string]string{"x-multi": "a,b", "x-github-event": "ping"}
				if !maps.Equal(got.Headers, want) {
					t.Errorf("headers = %v, want %v", got.Headers, want)
				}
			},
		},
		{
			name: "single-value headers when there are no multi-value headers",
			in: awsevents.APIGatewayProxyRequest{
				HTTPMethod: "GET",
				Headers:    map[string]string{"Content-Type": "application/json", "Cookie": "s=1"},
			},
			check: func(t *testing.T, got awsevents.APIGatewayV2HTTPRequest) {
				if got.Headers["content-type"] != "application/json" || !slices.Equal(got.Cookies, []string{"s=1"}) {
					t.Errorf("headers = %v, cookies = %q", got.Headers, got.Cookies)
				}
			},
		},
		{
			name: "multi-value query",
			in: awsevents.APIGatewayProxyRequest{
				HTTPMethod:                      "GET",
				QueryStringParameters:           map[string]string{"a": "2", "b": "x y"},
				MultiValueQueryStringParameters: map[string][]string{"a": {"1", "2"}, "b": {"x y"}},
			},
			check: func(t *testing.T, got awsevents.APIGatewayV2HTTPRequest) {
				if got.RawQueryString != "a=1&a=2&b=x+y" {
					t.Errorf("raw query = %q", got.RawQueryString)
				}
				if want := map[string]string{"a": "1,2", "b": "x y"}; !maps.Equal(got.QueryStringParameters, want) {
					t.Errorf("query = %v, want %v", got.QueryStringParameters, want)
				}
			},
		},
		{
			name: "base64 body",
			in: awsevents.APIGatewayProxyRequest{
				HTTPMethod:      "POST",
				Body:            base64.StdEncoding.EncodeToString([]byte(`{"zen":"hi"}`)),
				IsBase64Encoded: true,
			},
			check: func(t *testing.T, got awsevents.APIGatewayV2HTTPRequest) {
				if !got.IsBase64Encoded || got.Body != base64.StdEncoding.EncodeToString([]byte(`{"zen":"hi"}`)) {
					t.Errorf("body = %q, base64 %v", got.Body, got.IsBase64Encoded)
				}
			},
		},
		{
			name: "path, path parameters, and route",
			in: awsevents.APIGatewayProxyRequest{
				HTTPMethod:     "POST",
				Resource:       "/v1/{proxy+}",
				Path:           "/v1/webhooks",
				PathParameters: map[string]string{"proxy": "webhooks"},
				StageVariables: map[string]string{"k": "v"},
			},
			check: func(t *testing.T, got awsevents.APIGatewayV2HTTPRequest) {
				if got.Version != "2.0" || got.RouteKey != "POST /v1/{proxy+}" || got.RawPath != "/v1/webhooks" {
					t.Errorf("version %q route %q path %q", got.Version, got.RouteKey, got.RawPath)
				}
				if got.PathParameters["proxy"] != "webhooks" || got.StageVariables["k"] != "v" {
					t.Errorf("path parameters %v stage variables %v", got.PathParameters, got.StageVariables)
				}
				if got.RequestContext.HTTP.Method != http.MethodPost || got.RequestContext.HTTP.Path != "/v1/webhooks" {
					t.Errorf("http = %+v", got.RequestContext.HTTP)
				}
			},
		},
		{
			name: "request context and source ip",
			in: awsevents.APIGatewayProxyRequest{
				HTTPMethod: "GET",
				Resource:   "/{proxy+}",
				Path:       "/readyz",
				RequestContext: awsevents.APIGatewayProxyRequestContext{
					AccountID:        "123456789012",
					APIID:            "abc123",
					DomainName:       "ops.example.com",
					DomainPrefix:     "ops",
					RequestID:        "req-1",
					Stage:            "default",
					Protocol:         "HTTP/1.1",
					RequestTime:      "04/Dec/2026:12:00:00 +0000",
					RequestTimeEpoch: 1796385600000,
					Identity:         awsevents.APIGatewayRequestIdentity{SourceIP: "203.0.113.9", UserAgent: "GitHub-Hookshot/1"},
				},
			},
			check: func(t *testing.T, got awsevents.APIGatewayV2HTTPRequest) {
				want := awsevents.APIGatewayV2HTTPRequestContext{
					RouteKey:     "GET /{proxy+}",
					AccountID:    "123456789012",
					APIID:        "abc123",
					DomainName:   "ops.example.com",
					DomainPrefix: "ops",
					RequestID:    "req-1",
					Stage:        "default",
					Time:         "04/Dec/2026:12:00:00 +0000",
					TimeEpoch:    1796385600000,
					HTTP: awsevents.APIGatewayV2HTTPRequestContextHTTPDescription{
						Method:    "GET",
						Path:      "/readyz",
						Protocol:  "HTTP/1.1",
						SourceIP:  "203.0.113.9",
						UserAgent: "GitHub-Hookshot/1",
					},
				}
				g, _ := json.Marshal(got.RequestContext)
				w, _ := json.Marshal(want)
				if string(g) != string(w) {
					t.Errorf("request context = %s, want %s", g, w)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.check(t, fromRESTRequest(tt.in))
		})
	}
}

func TestToRESTResponse(t *testing.T) {
	b64 := func(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
	tests := []struct {
		name        string
		in          awsevents.APIGatewayV2HTTPResponse
		wantBody    string
		wantBase64  bool
		wantHeaders map[string][]string
	}{
		{
			name: "cookies become set-cookie values",
			in: awsevents.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusOK,
				Headers:    map[string]string{"Content-Type": "application/json", "X-Multi": "a, b"},
				Cookies:    []string{"c1=v1", "c2=v2; Path=/"},
				Body:       `{}`,
			},
			wantBody: `{}`,
			wantHeaders: map[string][]string{
				"Content-Type": {"application/json"},
				"X-Multi":      {"a, b"},
				"Set-Cookie":   {"c1=v1", "c2=v2; Path=/"},
			},
		},
		{
			name: "base64 json is returned as text",
			in: awsevents.APIGatewayV2HTTPResponse{
				Headers:         map[string]string{"content-type": "application/json; charset=utf-8"},
				Body:            b64([]byte(`{"status":"ok"}`)),
				IsBase64Encoded: true,
			},
			wantBody: `{"status":"ok"}`,
		},
		{
			name: "base64 html is returned as text",
			in: awsevents.APIGatewayV2HTTPResponse{
				Headers:         map[string]string{"Content-Type": "text/html; charset=utf-8"},
				Body:            b64([]byte("<p>hi</p>")),
				IsBase64Encoded: true,
			},
			wantBody: "<p>hi</p>",
		},
		{
			name: "base64 without a content type is returned as text",
			in: awsevents.APIGatewayV2HTTPResponse{
				Body:            b64([]byte("plain")),
				IsBase64Encoded: true,
			},
			wantBody: "plain",
		},
		{
			name: "png stays base64",
			in: awsevents.APIGatewayV2HTTPResponse{
				Headers:         map[string]string{"Content-Type": "image/png"},
				Body:            b64(pngBytes),
				IsBase64Encoded: true,
			},
			wantBody:   b64(pngBytes),
			wantBase64: true,
		},
		{
			name: "invalid base64 is left alone",
			in: awsevents.APIGatewayV2HTTPResponse{
				Headers:         map[string]string{"Content-Type": "text/plain"},
				Body:            "%%%",
				IsBase64Encoded: true,
			},
			wantBody:   "%%%",
			wantBase64: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := toRESTResponse(tt.in)
			if got.StatusCode != tt.in.StatusCode || got.Body != tt.wantBody || got.IsBase64Encoded != tt.wantBase64 {
				t.Errorf("response = %d %q base64 %v, want %q base64 %v", got.StatusCode, got.Body, got.IsBase64Encoded, tt.wantBody, tt.wantBase64)
			}
			if tt.wantHeaders != nil && !maps.EqualFunc(got.MultiValueHeaders, tt.wantHeaders, slices.Equal) {
				t.Errorf("headers = %v, want %v", got.MultiValueHeaders, tt.wantHeaders)
			}
		})
	}
}

func TestInvoke_RESTAPI(t *testing.T) {
	var got *http.Request
	var gotBody string
	svc := &fakeService{handler: func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		http.SetCookie(w, &http.Cookie{Name: "c1", Value: "v1"})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"queued"}`))
	}}

	event := `{
		"resource": "/v1/{proxy+}",
		"path": "/v1/webhooks",
		"httpMethod": "POST",
		"headers": {"Host": "ops.example.com", "X-GitHub-Event": "ping", "Cookie": "s=1; t=2"},
		"multiValueHeaders": {"Host": ["ops.example.com"], "X-GitHub-Event": ["ping"], "Cookie": ["s=1; t=2"]},
		"queryStringParameters": {"x": "2"},
		"multiValueQueryStringParameters": {"x": ["1", "2"]},
		"pathParameters": {"proxy": "webhooks"},
		"requestContext": {"stage": "default", "domainName": "ops.example.com", "httpMethod": "POST", "path": "/v1/webhooks", "identity": {"sourceIp": "203.0.113.9"}},
		"body": "` + base64.StdEncoding.EncodeToString([]byte(`{"zen":"hi"}`)) + `",
		"isBase64Encoded": true
	}`
	out, err := invoke(t, svc, event)
	if err != nil {
		t.Fatal(err)
	}

	if got.Method != http.MethodPost || got.URL.Path != "/v1/webhooks" || got.URL.RawQuery != "x=1&x=2" {
		t.Errorf("request = %s %s ? %s", got.Method, got.URL.Path, got.URL.RawQuery)
	}
	if gotBody != `{"zen":"hi"}` || got.Host != "ops.example.com" || got.RemoteAddr != "203.0.113.9" {
		t.Errorf("body %q host %q remote %q", gotBody, got.Host, got.RemoteAddr)
	}
	if got.Header.Get("X-GitHub-Event") != "ping" || got.Header.Get("Cookie") != "s=1; t=2" {
		t.Errorf("headers = %v", got.Header)
	}

	resp, ok := out.(awsevents.APIGatewayProxyResponse)
	if !ok {
		t.Fatalf("response is %T, want a rest api response", out)
	}
	if resp.StatusCode != http.StatusAccepted || resp.Body != `{"status":"queued"}` || resp.IsBase64Encoded {
		t.Errorf("response = %+v", resp)
	}
	if len(resp.MultiValueHeaders["Set-Cookie"]) != 1 || resp.MultiValueHeaders["Content-Type"][0] != "application/json" {
		t.Errorf("headers = %v", resp.MultiValueHeaders)
	}
}

func TestInvoke_RESTAPIBinaryResponse(t *testing.T) {
	svc := &fakeService{handler: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}}
	out, err := invoke(t, svc, `{"resource":"/{proxy+}","path":"/icon.png","httpMethod":"GET","requestContext":{"identity":{}}}`)
	if err != nil {
		t.Fatal(err)
	}
	resp, ok := out.(awsevents.APIGatewayProxyResponse)
	if !ok || !resp.IsBase64Encoded || resp.Body != base64.StdEncoding.EncodeToString(pngBytes) {
		t.Errorf("response = %#v, want base64 png", out)
	}
}

func TestInvoke_HTTPAPIStaysV2(t *testing.T) {
	svc := &fakeService{handler: func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "c1", Value: "v1"})
	}}
	// rawPath marks an http api request, whatever else the event has
	events := []string{
		`{"version":"2.0","rawPath":"/v1/webhooks","requestContext":{"http":{"method":"POST"}}}`,
		`{"version":"2.0","rawPath":"/v1/webhooks","httpMethod":"POST","requestContext":{"http":{"method":"POST"}}}`,
	}
	for _, event := range events {
		out, err := invoke(t, svc, event)
		if err != nil {
			t.Fatal(err)
		}
		resp, ok := out.(awsevents.APIGatewayV2HTTPResponse)
		if !ok || len(resp.Cookies) != 1 {
			t.Errorf("response to %s = %#v, want an http api response", event, out)
		}
	}
}
