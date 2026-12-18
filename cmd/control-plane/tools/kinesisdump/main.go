// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command kinesisdump writes all records of a Kinesis stream (every shard, from TRIM_HORIZON to the end) to files in two forms, so that the pipeline
// can later be replayed locally with the same logs:
//
//	go run ./tools/kinesisdump -region us-east-1 -stream aws-rds-das-cluster-ABC -out dir/
//
//	<out>/<stream>.raw.jsonl        records as received: shard, sequence_number, partition_key, approximate_arrival, data_b64
//	<out>/<stream>.plain.jsonl      decoded payload: for a DAS record the DatabaseActivityMonitoringRecord JSON obtained after KMS + AWS Encryption SDK + gzip
//	                              (context from the stream name), for a CloudWatch Logs envelope the gunzipped DATA_MESSAGE/CONTROL_MESSAGE JSON;
//	                              every line also carries the shard and sequence number of the source record
//	<out>/<stream>.summary.json     counts (records, decoded, undecodable) and, for DAS, counts by event type
//
// The default AWS credential chain is used (Kinesis read + KMS Decrypt for DAS). The read position is not saved and nothing is written to the stream. The encrypted raw
// copy cannot be opened once the KMS key is deleted; use the plaintext copy for replay. No secret value is written (including the data key).
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kinesis"
	kinesisTypes "github.com/aws/aws-sdk-go-v2/service/kinesis/types"
	"github.com/aws/aws-sdk-go-v2/service/kms"

	"github.com/qubesight/control-plane/internal/awsdas"
)

type rawRec struct {
	Shard              string `json:"shard"`
	SequenceNumber     string `json:"sequence_number"`
	PartitionKey       string `json:"partition_key"`
	ApproximateArrival string `json:"approximate_arrival"`
	DataB64            string `json:"data_b64"`
}

type plainRec struct {
	Shard          string          `json:"shard"`
	SequenceNumber string          `json:"sequence_number"`
	Kind           string          `json:"kind"` // das | cloudwatch | other
	Payload        json.RawMessage `json:"payload,omitempty"`
	Text           string          `json:"text,omitempty"`  // payload is not JSON
	Error          string          `json:"error,omitempty"` // could not be decoded
}

func main() {
	region := flag.String("region", "us-east-1", "AWS bölgesi")
	stream := flag.String("stream", "", "Kinesis akış adı")
	out := flag.String("out", ".", "çıktı dizini")
	flag.Parse()
	if *stream == "" {
		fmt.Fprintln(os.Stderr, "-stream is required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(*region))
	if err != nil {
		fail(err)
	}
	kc := kinesis.NewFromConfig(cfg)
	var dec *awsdas.Decryptor
	if encCtx, _, err := awsdas.EncryptionContextForStream(*stream); err == nil {
		dec = awsdas.NewDecryptor(kms.NewFromConfig(cfg), encCtx)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fail(err)
	}
	rawF, err := os.Create(filepath.Join(*out, *stream+".raw.jsonl"))
	if err != nil {
		fail(err)
	}
	defer rawF.Close()
	plainF, err := os.Create(filepath.Join(*out, *stream+".plain.jsonl"))
	if err != nil {
		fail(err)
	}
	defer plainF.Close()
	rawEnc, plainEnc := json.NewEncoder(rawF), json.NewEncoder(plainF)

	sum := map[string]any{"stream": *stream, "region": *region, "read_at": time.Now().UTC().Format(time.RFC3339)}
	records, decoded, failed := 0, 0, 0
	eventTypes := map[string]int{}
	shardCounts := map[string]int{}
	shards, err := kc.ListShards(ctx, &kinesis.ListShardsInput{StreamName: aws.String(*stream)})
	if err != nil {
		fail(err)
	}
	for _, sh := range shards.Shards {
		it, err := kc.GetShardIterator(ctx, &kinesis.GetShardIteratorInput{StreamName: aws.String(*stream), ShardId: sh.ShardId,
			ShardIteratorType: kinesisTypes.ShardIteratorTypeTrimHorizon})
		if err != nil {
			fail(err)
		}
		iter := it.ShardIterator
		for iter != nil {
			o, err := kc.GetRecords(ctx, &kinesis.GetRecordsInput{ShardIterator: iter, Limit: aws.Int32(1000)})
			if err != nil {
				var thr *kinesisTypes.ProvisionedThroughputExceededException
				if errorsAs(err, &thr) {
					time.Sleep(time.Second)
					continue
				}
				fail(err)
			}
			for _, r := range o.Records {
				records++
				shardCounts[aws.ToString(sh.ShardId)]++
				arr := ""
				if r.ApproximateArrivalTimestamp != nil {
					arr = r.ApproximateArrivalTimestamp.UTC().Format(time.RFC3339Nano)
				}
				_ = rawEnc.Encode(rawRec{Shard: aws.ToString(sh.ShardId), SequenceNumber: aws.ToString(r.SequenceNumber), PartitionKey: aws.ToString(r.PartitionKey),
					ApproximateArrival: arr, DataB64: base64.StdEncoding.EncodeToString(r.Data)})
				p := plainRec{Shard: aws.ToString(sh.ShardId), SequenceNumber: aws.ToString(r.SequenceNumber)}
				if env, ok, perr := awsdas.ParseEnvelope(r.Data); ok {
					p.Kind = "das"
					if perr != nil || dec == nil {
						p.Error = fmt.Sprint("DAS zarfı çözülemedi: ", perr, " (bağlam: akış adı)")
					} else if b, err := dec.Decode(ctx, env); err != nil {
						p.Error = err.Error()
					} else {
						doc := map[string]any{"type": b.Type, "clusterId": b.ClusterID, "instanceId": b.InstanceID, "version": env.Version, "databaseActivityEventList": b.Events}
						p.Payload, _ = json.Marshal(doc)
						for _, e := range b.Events {
							t, _ := e["type"].(string)
							eventTypes[t]++
						}
					}
				} else {
					data := r.Data
					if len(data) > 2 && data[0] == 0x1f && data[1] == 0x8b {
						if zr, err := gzip.NewReader(bytes.NewReader(data)); err == nil {
							if b, err := io.ReadAll(io.LimitReader(zr, 64<<20)); err == nil {
								data = b
								p.Kind = "cloudwatch"
							}
						}
					}
					if p.Kind == "" {
						p.Kind = "other"
					}
					if json.Valid(data) {
						p.Payload = append(json.RawMessage(nil), data...)
					} else {
						p.Text = string(data)
					}
				}
				if p.Error != "" {
					failed++
				} else {
					decoded++
				}
				_ = plainEnc.Encode(p)
			}
			if len(o.Records) == 0 && aws.ToInt64(o.MillisBehindLatest) == 0 {
				break
			}
			iter = o.NextShardIterator
			time.Sleep(210 * time.Millisecond) // at most 5 GetRecords per second per shard
		}
	}
	sum["records"], sum["decoded"], sum["failed"], sum["shards"] = records, decoded, failed, shardCounts
	if len(eventTypes) > 0 {
		sum["das_event_types"] = eventTypes
	}
	if dec != nil {
		st := dec.Stats()
		sum["kms_calls"] = st.KMSCalls
	}
	b, _ := json.MarshalIndent(sum, "", "  ")
	if err := os.WriteFile(filepath.Join(*out, *stream+".summary.json"), b, 0o644); err != nil {
		fail(err)
	}
	fmt.Println(string(b))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "kinesisdump:", err)
	os.Exit(1)
}

func errorsAs(err error, target any) bool { return errors.As(err, target) }
