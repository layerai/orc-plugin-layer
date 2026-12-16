//go:build wasip1

package main

import (
	"context"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/storage"
)

// backend stores a project's outputs as files in a Layer project, each one
// uploaded with its SHA-256, which Layer checks. orc moves the bytes: uploads
// go to Google Cloud Storage through an upload session the plugin opens,
// downloads come from Layer's media host. PutURL returns the new file's ID,
// which orc keeps in its state and passes back with every file.
//
// Layer's API cannot yet read a file by its ID, so Has and GetURL find the
// file's size and URL by its hash for now. Once GET /files/{file_id} ships,
// they read the file orc passed instead, and the hash lookup goes.
type backend struct{}

// backendClient reads the config a backend needs, config.project included.
func backendClient() (*layer.Client, inference.Config, uuid.UUID, error) {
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

func (backend) Has(held []sdk.File) ([]sdk.File, error) {
	c, cfg, project, err := backendClient()
	if err != nil {
		return nil, err
	}

	refs := make([]string, 0, len(held))
	for _, f := range held {
		refs = append(refs, f.Ref)
	}

	batches, err := storage.Hashes(refs)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}

	var files []sdk.File
	for _, batch := range batches {
		found, err := lookup(context.Background(), c, cfg.Workspace, &project, batch)
		if err != nil {
			return nil, protocolError(err)
		}
		for _, f := range found {
			files = append(files, sdk.File{Ref: storage.Ref(f.Sha256), Size: int64(f.SizeBytes), MediaType: f.ContentType, ID: f.FileId.String()})
		}
	}

	return files, nil
}

func (backend) PutURL(f sdk.File) (*sdk.Transfer, error) {
	c, cfg, project, err := backendClient()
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

func (backend) GetURL(f sdk.File) (*sdk.Transfer, error) {
	ref := f.Ref

	c, cfg, project, err := backendClient()
	if err != nil {
		return nil, err
	}

	sum, err := storage.Hash(ref)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}

	found, err := lookup(context.Background(), c, cfg.Workspace, &project, []string{sum})
	if err != nil {
		return nil, protocolError(err)
	}
	if len(found) == 0 {
		return nil, sdk.Errorf(sdk.CodeNotFound, "Layer project %s holds no file %s", project, ref)
	}

	// A public URL on Layer's media host: no credential.
	return &sdk.Transfer{URL: found[0].Url, Method: "GET"}, nil
}

// lookup finds the files with these hashes in a project, or in the whole
// workspace when project is nil.
func lookup(ctx context.Context, c *layer.Client, workspace uuid.UUID, project *uuid.UUID, hashes []string) ([]api.FileByHashOutput, error) {
	body := api.LookupFilesV2JSONRequestBody{Sha256: hashes}
	if project != nil {
		body.ProjectId = nullable.NewNullableWithValue(*project)
	}

	resp, err := c.API.LookupFilesV2WithResponse(ctx, workspace, &api.LookupFilesV2Params{}, body)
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
