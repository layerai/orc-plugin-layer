//go:build wasip1

package main

import (
	"context"

	"github.com/google/uuid"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/storage"
)

// projectStorage stores a project's outputs as files in a Layer project, each one
// uploaded with its SHA-256, which Layer checks. orc moves the bytes: uploads
// go to Google Cloud Storage through an upload session the plugin opens,
// downloads come from Layer's media host. PutURL returns the new file's ID,
// which orc keeps in its state and passes back with every file; Has and
// GetURL read the files by those IDs. A file orc holds no ID for is one the
// storage does not have, and orc uploads it.
type projectStorage struct{}

// storageClient reads the config storage needs, config.project included.
func storageClient() (*layer.Client, inference.Config, uuid.UUID, error) {
	cfg, err := config()
	if err != nil {
		return nil, cfg, uuid.Nil, err
	}
	if cfg.Project == nil {
		return nil, cfg, uuid.Nil, sdk.Errorf(sdk.CodeInvalidInput, "config.project is required to store outputs in Layer: the ID of the Layer project that keeps them")
	}

	c, err := client(cfg)
	if err != nil {
		return nil, cfg, uuid.Nil, err
	}

	return c, cfg, *cfg.Project, nil
}

func (projectStorage) Has(held []sdk.File) ([]sdk.File, error) {
	c, cfg, project, err := storageClient()
	if err != nil {
		return nil, err
	}

	wanted := storage.Wanted{}
	for _, f := range held {
		if err := wanted.Add(f.Ref, f.ID); err != nil {
			return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
		}
	}

	var files []sdk.File
	for _, batch := range wanted.Batches() {
		found, err := readFiles(context.Background(), c, cfg.Workspace, batch)
		if err != nil {
			return nil, protocolError(err)
		}
		for _, f := range found {
			ref, ok := wanted.Match(file(f), project)
			if ok && storage.Stored(string(f.Status)) {
				files = append(files, sdk.File{Ref: ref, Size: int64(f.SizeBytes), MediaType: f.ContentType, ID: f.FileId.String()})
			}
		}
	}

	return files, nil
}

func (projectStorage) PutURL(f sdk.File) (*sdk.Transfer, error) {
	c, cfg, project, err := storageClient()
	if err != nil {
		return nil, err
	}

	sum, err := storage.Hash(f.Ref)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}
	mediaType := storage.MediaType(f.MediaType)

	upload, err := c.StartUpload(context.Background(), cfg.Workspace, "", mediaType, f.Size, layer.WithSHA256(sum), layer.WithProject(project))
	if err != nil {
		return nil, protocolError(err)
	}

	return &sdk.Transfer{URL: upload.SessionURL, Method: "PUT", Headers: map[string]string{"Content-Type": mediaType}, ID: upload.FileID.String()}, nil
}

func (projectStorage) GetURL(f sdk.File) (*sdk.Transfer, error) {
	c, cfg, project, err := storageClient()
	if err != nil {
		return nil, err
	}

	wanted := storage.Wanted{}
	if err := wanted.Add(f.Ref, f.ID); err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}
	batches := wanted.Batches()
	if len(batches) == 0 {
		return nil, sdk.Errorf(sdk.CodeNotFound, "orc holds no Layer file ID for %s", f.Ref)
	}

	found, err := readFiles(context.Background(), c, cfg.Workspace, batches[0])
	if err != nil {
		return nil, protocolError(err)
	}
	for _, got := range found {
		if _, ok := wanted.Match(file(got), project); !ok {
			continue
		}

		switch got.Status {
		case api.FileProcessingStatusReady:
			// A public URL on Layer's media host: no credential.
			return &sdk.Transfer{URL: got.Url, Method: "GET"}, nil
		case api.FileProcessingStatusProcessing:
			return nil, &sdk.Error{Code: sdk.CodeUnavailable, Message: "Layer is still processing file " + f.ID, Retryable: true}
		}
	}

	return nil, sdk.Errorf(sdk.CodeNotFound, "Layer project %s holds no file %s with %s", project, f.ID, f.Ref)
}

// file is what storage checks of a Layer file.
func file(f api.FileOutput) storage.File {
	sum, _ := f.Sha256.Get()
	project, _ := f.ProjectId.Get()

	return storage.File{ID: f.FileId, SHA256: sum, Project: project}
}

// readFiles reads the files with these IDs that the caller can see. Layer
// leaves out an ID that names no such file.
func readFiles(ctx context.Context, c *layer.Client, workspace uuid.UUID, ids []uuid.UUID) ([]api.FileOutput, error) {
	resp, err := c.API.BatchGetFilesV2WithResponse(ctx, workspace, &api.BatchGetFilesV2Params{}, api.BatchGetFilesV2JSONRequestBody{FileIds: ids})
	if err != nil {
		return nil, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, nil
	}

	return resp.JSON200.Files, nil
}
