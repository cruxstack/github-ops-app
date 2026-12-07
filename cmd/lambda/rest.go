package main

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	awsevents "github.com/aws/aws-lambda-go/events"
)

// fromRESTRequest converts an API Gateway REST API request (payload format
// 1.0) to the HTTP API request (2.0) that serveHTTP handles.
func fromRESTRequest(e awsevents.APIGatewayProxyRequest) awsevents.APIGatewayV2HTTPRequest {
	routeKey := e.HTTPMethod + " " + e.Resource
	out := awsevents.APIGatewayV2HTTPRequest{
		Version:  "2.0",
		RouteKey: routeKey,
		// rest apis leave the stage out of the path
		RawPath:         e.Path,
		RawQueryString:  url.Values(e.MultiValueQueryStringParameters).Encode(),
		PathParameters:  e.PathParameters,
		StageVariables:  e.StageVariables,
		Body:            e.Body,
		IsBase64Encoded: e.IsBase64Encoded,
		RequestContext: awsevents.APIGatewayV2HTTPRequestContext{
			RouteKey:     routeKey,
			AccountID:    e.RequestContext.AccountID,
			APIID:        e.RequestContext.APIID,
			DomainName:   e.RequestContext.DomainName,
			DomainPrefix: e.RequestContext.DomainPrefix,
			RequestID:    e.RequestContext.RequestID,
			Stage:        e.RequestContext.Stage,
			Time:         e.RequestContext.RequestTime,
			TimeEpoch:    e.RequestContext.RequestTimeEpoch,
			HTTP: awsevents.APIGatewayV2HTTPRequestContextHTTPDescription{
				Method:    e.HTTPMethod,
				Path:      e.Path,
				Protocol:  e.RequestContext.Protocol,
				SourceIP:  e.RequestContext.Identity.SourceIP,
				UserAgent: e.RequestContext.Identity.UserAgent,
			},
		},
	}

	if len(e.MultiValueQueryStringParameters) > 0 {
		out.QueryStringParameters = make(map[string]string, len(e.MultiValueQueryStringParameters))
		for name, values := range e.MultiValueQueryStringParameters {
			out.QueryStringParameters[name] = strings.Join(values, ",")
		}
	}

	headers := e.MultiValueHeaders
	if len(headers) == 0 {
		headers = make(map[string][]string, len(e.Headers))
		for name, value := range e.Headers {
			headers[name] = []string{value}
		}
	}
	// http apis lower-case header names, join repeated values with commas,
	// and pass cookies apart from the headers
	joined := make(map[string][]string, len(headers))
	for name, values := range headers {
		name = strings.ToLower(name)
		if name == "cookie" {
			for _, value := range values {
				for c := range strings.SplitSeq(value, ";") {
					if c = strings.TrimSpace(c); c != "" {
						out.Cookies = append(out.Cookies, c)
					}
				}
			}
			continue
		}
		joined[name] = append(joined[name], values...)
	}
	out.Headers = make(map[string]string, len(joined))
	for name, values := range joined {
		out.Headers[name] = strings.Join(values, ",")
	}
	return out
}

// toRESTResponse converts an HTTP API response (2.0) to a REST API response
// (1.0).
func toRESTResponse(r awsevents.APIGatewayV2HTTPResponse) awsevents.APIGatewayProxyResponse {
	out := awsevents.APIGatewayProxyResponse{
		StatusCode:        r.StatusCode,
		MultiValueHeaders: make(map[string][]string, len(r.Headers)+1),
		Body:              r.Body,
		IsBase64Encoded:   r.IsBase64Encoded,
	}
	contentType := ""
	for name, value := range r.Headers {
		out.MultiValueHeaders[name] = []string{value}
		if http.CanonicalHeaderKey(name) == "Content-Type" {
			contentType = value
		}
	}
	if len(r.Cookies) > 0 {
		out.MultiValueHeaders["Set-Cookie"] = append(out.MultiValueHeaders["Set-Cookie"], r.Cookies...)
	}

	// rest apis decode a base64 body only when the request's accept header
	// matches a binary media type, and go clients send none; text goes back
	// as text
	if r.IsBase64Encoded && isTextContentType(contentType) {
		if decoded, err := base64.StdEncoding.DecodeString(r.Body); err == nil {
			out.Body = string(decoded)
			out.IsBase64Encoded = false
		}
	}
	return out
}

// isTextContentType reports whether a response of the content type is text.
func isTextContentType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if ct == "" || strings.HasPrefix(ct, "text/") {
		return true
	}
	for _, s := range []string{"json", "xml", "javascript", "yaml", "x-www-form-urlencoded", "x-sh", "graphql"} {
		if strings.Contains(ct, s) {
			return true
		}
	}
	return false
}
