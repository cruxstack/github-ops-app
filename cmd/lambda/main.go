// Command lambda runs github-ops-app as an AWS Lambda function. It handles
// API Gateway REST API (payload format 1.0) and HTTP API (2.0) requests,
// which carry GitHub webhooks, Slack commands, and admin requests;
// EventBridge events, which run scheduled actions; and its own asynchronous
// invocations, which run jobs started from Slack.
package main

import (
	"context"
	"log/slog"
	"os"
	"sync"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awslambda "github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/cruxstack/github-ops-app/internal/app"
	"github.com/cruxstack/github-ops-app/internal/config"
	"github.com/cruxstack/github-ops-app/internal/service"
)

// version is set at build time with -ldflags "-X main.version=v1.0.0".
var version = "dev"

func main() {
	var level slog.LevelVar
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: &level}))
	slog.SetDefault(logger)

	boot, err := config.LoadBootstrap(config.ProcessEnv())
	if err != nil {
		logger.Error("invalid configuration", "version", version, "error", err.Error())
		os.Exit(1)
	}
	level.Set(boot.LogLevel)

	// the application configuration loads on the first invocation, and is
	// retried on later ones until it succeeds
	var newClient sync.Once
	var client invoker
	var clientErr error
	dispatcher := newDispatcher(func(ctx context.Context) (invoker, error) {
		newClient.Do(func() {
			cfg, err := awsconfig.LoadDefaultConfig(ctx)
			client, clientErr = awslambda.NewFromConfig(cfg), err
		})
		return client, clientErr
	})

	svc, err := service.New(boot, service.Options{
		Mode:       service.ModeLambda,
		Logger:     logger,
		AppOptions: []app.Option{app.WithDispatcher(dispatcher)},
	})
	if err != nil {
		logger.Error("failed to create service", "version", version, "error", err.Error())
		os.Exit(1)
	}

	logger.Info("starting", "version", version)
	lambda.Start(newHandler(svc, logger).invoke)
}
