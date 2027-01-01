// Package queue sends and receives "this delivery is ready" messages on SQS.
// It holds nothing that Postgres doesn't, so losing messages is safe.
package queue

import (
	"context"
	"errors"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

// BatchSize is the most messages SQS moves in one request.
const BatchSize = 10

type Queue struct {
	client *sqs.Client
	name   string
	url    string
}

type Message struct {
	DeliveryID int64
	receipt    string
}

// Open creates the queue if it does not exist. The standard AWS environment
// variables configure it, including AWS_ENDPOINT_URL_SQS for an emulator.
func Open(ctx context.Context, name string) (*Queue, error) {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	q := &Queue{client: sqs.NewFromConfig(cfg), name: name}
	out, err := q.client.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: &q.name})
	if err != nil {
		return nil, err
	}
	q.url = *out.QueueUrl
	return q, nil
}

// repair recreates the queue if err says it is gone, which happens when the
// in-memory emulator restarts. The URL stays the same.
func (q *Queue) repair(ctx context.Context, err error) {
	var gone *types.QueueDoesNotExist
	if errors.As(err, &gone) {
		q.client.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: &q.name})
	}
}

// Send sends one message per ID, at most BatchSize, and returns the IDs that
// were not accepted.
func (q *Queue) Send(ctx context.Context, ids []int64) (unsent []int64, err error) {
	entries := make([]types.SendMessageBatchRequestEntry, len(ids))
	for i, id := range ids {
		text := strconv.FormatInt(id, 10)
		entries[i] = types.SendMessageBatchRequestEntry{Id: aws.String(text), MessageBody: aws.String(text)}
	}
	out, err := q.client.SendMessageBatch(ctx, &sqs.SendMessageBatchInput{QueueUrl: &q.url, Entries: entries})
	if err != nil {
		q.repair(ctx, err)
		return ids, err
	}
	for _, f := range out.Failed {
		if id, parseErr := strconv.ParseInt(aws.ToString(f.Id), 10, 64); parseErr == nil {
			unsent = append(unsent, id)
			err = errors.New(aws.ToString(f.Message))
		}
	}
	return unsent, err
}

// Receive waits up to five seconds for messages and returns at most max.
func (q *Queue) Receive(ctx context.Context, max int) ([]Message, error) {
	out, err := q.client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
		QueueUrl:            &q.url,
		MaxNumberOfMessages: int32(min(max, BatchSize)),
		WaitTimeSeconds:     5,
		// A message is only needed until the delivery is claimed, which takes
		// milliseconds. SQS can also hand messages to a worker that just died,
		// and they stay hidden from the others for this long.
		VisibilityTimeout: 5,
	})
	if err != nil {
		q.repair(ctx, err)
		return nil, err
	}
	messages := make([]Message, 0, len(out.Messages))
	for _, m := range out.Messages {
		// A body that is not a number matches no delivery and is discarded as stale.
		id, _ := strconv.ParseInt(aws.ToString(m.Body), 10, 64)
		messages = append(messages, Message{id, aws.ToString(m.ReceiptHandle)})
	}
	return messages, nil
}

func (q *Queue) Delete(ctx context.Context, messages []Message) error {
	entries := make([]types.DeleteMessageBatchRequestEntry, len(messages))
	for i, m := range messages {
		entries[i] = types.DeleteMessageBatchRequestEntry{Id: aws.String(strconv.Itoa(i)), ReceiptHandle: &m.receipt}
	}
	_, err := q.client.DeleteMessageBatch(ctx, &sqs.DeleteMessageBatchInput{QueueUrl: &q.url, Entries: entries})
	return err
}

// Depth is roughly how many messages are in the queue, including received ones
// that are not deleted yet.
func (q *Queue) Depth(ctx context.Context) (int, error) {
	out, err := q.client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl: &q.url,
		AttributeNames: []types.QueueAttributeName{
			types.QueueAttributeNameApproximateNumberOfMessages,
			types.QueueAttributeNameApproximateNumberOfMessagesNotVisible,
		},
	})
	if err != nil {
		q.repair(ctx, err)
		return 0, err
	}
	total := 0
	for _, v := range out.Attributes {
		n, err := strconv.Atoi(v)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}
