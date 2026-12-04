// The kalfda sqs adapter: the reference implementation of the `sqs`
// invocation mode's contract.
//
// A generic sidecar (one image per transport, written once, identical
// across all runtimes and languages): it long-polls the SQS queue with
// the function pod's credentials, POSTs each message to the function
// container on localhost as a CloudEvents envelope (binary mode - the
// exact envelope the interceptor/kalf emit produce), and acks (deletes
// the message) on 2xx. Non-2xx leaves the message for redelivery per
// the queue's own policy.
//
// Configuration is environment only (mode configuration is a config
// update and a pod roll - never a rebuild):
//
//	QUEUE_URL          the queue to consume (required)
//	FUNCTION_ENDPOINT  where the function's http wrapper listens
//	                   (default http://localhost:8080)
//	EVENTTYPE          the CloudEvents type for messages that do not
//	                   carry a "ce-type" message attribute (the
//	                   default eventtype of the binding)
//	POLL_WAIT_SECONDS  long-poll wait (default 20)
//	MAX_MESSAGES       receive batch size, 1-10 (default 5)
//
// AWS credentials come from the environment - natively IRSA
// (AWS_ROLE_ARN + AWS_WEB_IDENTITY_TOKEN_FILE, projected by the
// serving operator) or any other SDK chain.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	queueURL := os.Getenv("QUEUE_URL")
	if queueURL == "" {
		log.Fatal("QUEUE_URL is required")
	}
	endpoint := envOr("FUNCTION_ENDPOINT", "http://localhost:8080")
	eventtype := os.Getenv("EVENTTYPE")
	pollWait, _ := strconv.Atoi(envOr("POLL_WAIT_SECONDS", "20"))
	maxMessages, _ := strconv.Atoi(envOr("MAX_MESSAGES", "5"))
	if maxMessages < 1 || maxMessages > 10 {
		maxMessages = 5
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		log.Fatalf("aws config: %v", err)
	}
	client := sqs.NewFromConfig(cfg)
	httpClient := &http.Client{Timeout: 10 * time.Minute} // the handler may be slow; the queue holds the deadline

	log.Printf("sqs adapter: consuming %s -> %s (eventtype=%q)", queueURL, endpoint, eventtype)

	for {
		if ctx.Err() != nil {
			log.Printf("shutting down: %v", ctx.Err())
			return
		}
		if err := pollOnce(ctx, client, httpClient, queueURL, endpoint, eventtype, int32(pollWait), int32(maxMessages)); err != nil {
			if ctx.Err() == nil {
				log.Printf("poll error (will retry): %v", err)
				time.Sleep(5 * time.Second)
			}
		}
	}
}

func pollOnce(ctx context.Context, client *sqs.Client, httpClient *http.Client, queueURL, endpoint, eventtype string, wait, max int32) error {
	out, err := client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
		QueueUrl:              aws.String(queueURL),
		WaitTimeSeconds:       wait,
		MaxNumberOfMessages:   max,
		MessageAttributeNames: []string{"All"},
	})
	if err != nil {
		return fmt.Errorf("receive: %w", err)
	}
	for _, msg := range out.Messages {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := deliver(ctx, httpClient, endpoint, eventtype, queueURL, msg); err != nil {
			// ack-on-2xx is the contract: a non-2xx delivery leaves the
			// message for the queue's redelivery policy
			log.Printf("delivery failed (message NOT acked, will redeliver): %v", err)
			continue
		}
		if _, err := client.DeleteMessage(ctx, &sqs.DeleteMessageInput{
			QueueUrl:      aws.String(queueURL),
			ReceiptHandle: msg.ReceiptHandle,
		}); err != nil {
			log.Printf("delete failed (message will reappear after visibility timeout): %v", err)
		}
	}
	return nil
}

// deliver POSTs one message as a CloudEvents envelope in binary mode:
// Ce-Type/Ce-Source/Ce-Id headers, raw body - byte-identical to what
// `kalf emit` and the http interceptor produce (the parity is the
// contract; see the parity test).
func deliver(ctx context.Context, httpClient *http.Client, endpoint, eventtype, queueURL string, msg types.Message) error {
	ceType := eventtype
	if attr, ok := msg.MessageAttributes["ce-type"]; ok {
		ceType = aws.ToString(attr.StringValue)
	}
	if ceType == "" {
		return errors.New("no eventtype: neither the ce-type message attribute nor the EVENTTYPE default is set")
	}

	body := []byte(aws.ToString(msg.Body))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Ce-Type", ceType)
	req.Header.Set("Ce-Source", queueURL)
	req.Header.Set("Ce-Id", aws.ToString(msg.MessageId))
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("post to function: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("function returned %s (message not acked)", resp.Status)
	}
	log.Printf("delivered %s (type=%s, %d bytes) -> %s", aws.ToString(msg.MessageId), ceType, len(body), resp.Status)
	return nil
}
