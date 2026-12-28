package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/webdav"
)

// webdavRemoteAdapter 将纯 Go 标准库 *webdav.Client 适配为解耦的 media.RemoteStorageClient 接口，
// 保持 internal/media 不直接依赖 internal/webdav，并精确映射哨兵错误与脱敏语义。
type webdavRemoteAdapter struct {
	client *webdav.Client
}

func newWebDAVRemoteAdapter(client *webdav.Client) media.RemoteStorageClient {
	if client == nil {
		client = webdav.NewClient(webdav.ClientOptions{})
	}
	return &webdavRemoteAdapter{client: client}
}

func toWebDAVNode(n media.RemoteNode) webdav.NodeConfig {
	return webdav.NodeConfig{
		ID:       n.ID,
		Name:     n.Name,
		URL:      n.URL,
		RootPath: n.RootPath,
		Username: n.Username,
		Password: n.Password,
		Enabled:  n.Enabled,
	}
}

func mapWebDAVError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, webdav.ErrNodeDisabled):
		return fmt.Errorf("%w: %v", media.ErrRemoteNodeDisabled, err)
	case errors.Is(err, webdav.ErrNotFound):
		return fmt.Errorf("%w: %v", media.ErrRemoteNotFound, err)
	case errors.Is(err, webdav.ErrIntegrityMismatch):
		return fmt.Errorf("%w: %v", media.ErrRemoteIntegrityMismatch, err)
	case errors.Is(err, webdav.ErrObjectConflict):
		return fmt.Errorf("%w: %v", media.ErrRemoteObjectConflict, err)
	default:
		return err
	}
}

func (a *webdavRemoteAdapter) TestConnection(ctx context.Context, node media.RemoteNode) (media.RemoteTestResult, error) {
	res, err := a.client.TestConnection(ctx, toWebDAVNode(node))
	out := media.RemoteTestResult{
		OK:         res.OK,
		StatusCode: res.StatusCode,
		RootExists: res.RootExists,
		LatencyMs:  res.LatencyMs,
		Message:    res.Message,
	}
	return out, mapWebDAVError(err)
}

func (a *webdavRemoteAdapter) Put(ctx context.Context, node media.RemoteNode, objectRel string, content []byte, contentType string) error {
	return mapWebDAVError(a.client.Put(ctx, toWebDAVNode(node), objectRel, content, contentType))
}

func (a *webdavRemoteAdapter) Head(ctx context.Context, node media.RemoteNode, objectRel string) (media.RemoteObjectInfo, bool, error) {
	info, exists, err := a.client.Head(ctx, toWebDAVNode(node), objectRel)
	return media.RemoteObjectInfo{
		Size:         info.Size,
		ETag:         info.ETag,
		ContentType:  info.ContentType,
		LastModified: info.LastModified,
	}, exists, mapWebDAVError(err)
}

func (a *webdavRemoteAdapter) Get(ctx context.Context, node media.RemoteNode, objectRel string, maxBytes int64) ([]byte, media.RemoteObjectInfo, error) {
	data, info, err := a.client.Get(ctx, toWebDAVNode(node), objectRel, maxBytes)
	return data, media.RemoteObjectInfo{
		Size:         info.Size,
		ETag:         info.ETag,
		ContentType:  info.ContentType,
		LastModified: info.LastModified,
	}, mapWebDAVError(err)
}

func (a *webdavRemoteAdapter) VerifyIntegrity(ctx context.Context, node media.RemoteNode, objectRel string, expectedSize int64, expectedSHA256 string) (media.RemoteVerifyResult, error) {
	res, err := a.client.VerifyIntegrity(ctx, toWebDAVNode(node), objectRel, expectedSize, expectedSHA256)
	return media.RemoteVerifyResult{
		Matched:        res.Matched,
		Exists:         res.Exists,
		ActualSize:     res.ActualSize,
		ActualSHA256:   res.ActualSHA256,
		MismatchReason: res.MismatchReason,
	}, mapWebDAVError(err)
}

func (a *webdavRemoteAdapter) Delete(ctx context.Context, node media.RemoteNode, objectRel string) (bool, error) {
	deleted, err := a.client.Delete(ctx, toWebDAVNode(node), objectRel)
	return deleted, mapWebDAVError(err)
}

// CloseIdleConnections 透传释放底层 WebDAV 客户端持有的空闲网络连接。
func (a *webdavRemoteAdapter) CloseIdleConnections() {
	if a == nil || a.client == nil {
		return
	}
	a.client.CloseIdleConnections()
}
