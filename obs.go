package main

import (
	"errors"

	"github.com/andreykaipov/goobs"
)

var (
	ErrNoOutputPathReturned = errors.New("OBS did not return an output path")
	ErrOBSNotRunning        = errors.New("OBS is not running")
)

type obsClient interface {
	StartRecording() error
	StopRecording() (string, error)
	IsRecording() (bool, error)
	Close() error
}

type goobsClient struct {
	client *goobs.Client
}

func connectOBS(host, pass string) (obsClient, error) {
	var opts []goobs.Option
	if pass != "" {
		opts = append(opts, goobs.WithPassword(pass))
	}
	client, err := goobs.New(host, opts...)
	if err != nil {
		return nil, err
	}
	return &goobsClient{client: client}, nil
}

func (c *goobsClient) StartRecording() error {
	_, err := c.client.Record.StartRecord()
	return err
}

func (c *goobsClient) StopRecording() (string, error) {
	resp, err := c.client.Record.StopRecord()
	if err != nil {
		return "", err
	}
	if resp.OutputPath == "" {
		return "", ErrNoOutputPathReturned
	}
	return resp.OutputPath, nil
}

func (c *goobsClient) IsRecording() (bool, error) {
	resp, err := c.client.Record.GetRecordStatus()
	if err != nil {
		return false, err
	}
	return resp.OutputActive, nil
}

func (c *goobsClient) Close() error {
	return c.client.Disconnect()
}
