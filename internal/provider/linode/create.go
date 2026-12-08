package linode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// CreateInstance deploys a new Linode from an image (POST /linode/instances).
// opts.Region, opts.Type and opts.Image are required; authentication needs
// RootPass or AuthorizedKeys (see CreateOptions).
func (c *Client) CreateInstance(ctx context.Context, opts CreateOptions) (Instance, error) {
	if opts.Region == "" || opts.Type == "" || opts.Image == "" {
		return Instance{}, fmt.Errorf("linode api: region, type and image are required")
	}
	body, err := json.Marshal(opts)
	if err != nil {
		return Instance{}, fmt.Errorf("linode api: %w", err)
	}
	var inst Instance
	err = c.do(ctx, http.MethodPost, "/linode/instances", bytes.NewReader(body), &inst)
	return inst, err
}

// DeleteInstance permanently removes a Linode and its disks (DELETE
// /linode/instances/{id}). Unreserved (ephemeral) IP addresses are released;
// reserved IPs return to the account pool.
func (c *Client) DeleteInstance(ctx context.Context, id int) error {
	// Linode 的 DELETE instance 名义上连带删盘，但实际偶发残留磁盘
	// （计费仍在走）：显式先删盘再删机，磁盘删不掉就不删机，避免半吊子状态。
	disks, err := c.ListDisks(ctx, id)
	if err != nil {
		return fmt.Errorf("linode api: %w", err)
	}
	for _, d := range disks {
		if err := c.DeleteDisk(ctx, d.ID); err != nil {
			// 404 = 磁盘已不存在（并发删除/已清理过），视为已删除，不算失败
			var de *APIError
			if errors.As(err, &de) && de.StatusCode == http.StatusNotFound {
				continue
			}
			return fmt.Errorf("linode api: 删除磁盘 %d 失败: %w", d.ID, err)
		}
	}
	return c.do(ctx, http.MethodDelete, "/linode/instances/"+strconv.Itoa(id), nil, nil)
}

// ListDisks returns the disks attached to an instance
// (GET /linode/instances/{id}/disks).
func (c *Client) ListDisks(ctx context.Context, id int) ([]Disk, error) {
	return paginate[Disk](c, ctx, "/linode/instances/"+strconv.Itoa(id)+"/disks")
}

// DeleteDisk permanently removes a disk (DELETE /linode/disks/{id}).
func (c *Client) DeleteDisk(ctx context.Context, diskID int) error {
	return c.do(ctx, http.MethodDelete, "/linode/disks/"+strconv.Itoa(diskID), nil, nil)
}
