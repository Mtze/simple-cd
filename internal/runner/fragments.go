package runner

import (
	"context"
	"net/url"

	"github.com/Mtze/simple-cd/internal/config"
)

// Labels and annotations of a project fragment. They carry no dots, so
// Terraform can name the receipt in a field path.
const (
	fragmentLabel      = "simple-cd/config"
	fragmentLabelValue = "project"
	fragmentKey        = "project.yaml"
	annotationAccepted = "simple-cd/accepted"
	annotationError    = "simple-cd/error"
)

// ConfigFragments reads project fragments of the configuration from labelled
// ConfigMaps in Kube.Namespace, the server's own namespace, and writes the
// receipt back as annotations.
type ConfigFragments struct{ Kube *Kube }

func (c ConfigFragments) path() string {
	return "/api/v1/namespaces/" + c.Kube.Namespace + "/configmaps"
}

func (c ConfigFragments) List(ctx context.Context) ([]config.Fragment, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
		} `json:"items"`
	}
	sel := url.QueryEscape(fragmentLabel + "=" + fragmentLabelValue)
	if err := c.Kube.call(ctx, "GET", c.path()+"?labelSelector="+sel, nil, &list); err != nil {
		return nil, err
	}
	out := make([]config.Fragment, 0, len(list.Items))
	for _, cm := range list.Items {
		out = append(out, config.Fragment{
			Name:     cm.Metadata.Name,
			Data:     []byte(cm.Data[fragmentKey]),
			Accepted: cm.Metadata.Annotations[annotationAccepted],
			Error:    cm.Metadata.Annotations[annotationError],
		})
	}
	return out, nil
}

func (c ConfigFragments) Receipt(ctx context.Context, name, accepted, errMsg string) error {
	// In a merge patch null removes the annotation.
	val := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	patch := map[string]any{"metadata": map[string]any{"annotations": map[string]any{
		annotationAccepted: val(accepted),
		annotationError:    val(errMsg),
	}}}
	return c.Kube.call(ctx, "PATCH", c.path()+"/"+name, patch, nil)
}
