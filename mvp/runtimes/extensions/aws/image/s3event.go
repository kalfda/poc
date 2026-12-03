// Package aws is the go-side content of the aws extension: a managed
// library the go runtime's materialization merges into every composing
// function's generated go.mod. The types mirror the AWS Lambda
// events.S3Event shapes, so function code written against them is
// portable to a real Lambda deployment.
package aws

// S3Event is the payload of com.amazonaws.s3.* eventtypes: the CloudEvents
// envelope's body, decoded (by the eventtype template's adapter glue)
// before the function's typed handler runs.
type S3Event struct {
	Records []S3EventRecord `json:"Records"`
}

type S3EventRecord struct {
	EventName string `json:"eventName"`
	S3        S3     `json:"s3"`
}

type S3 struct {
	Bucket Bucket `json:"bucket"`
	Object Object `json:"object"`
}

type Bucket struct {
	Name string `json:"name"`
}

type Object struct {
	Key string `json:"key"`
}
