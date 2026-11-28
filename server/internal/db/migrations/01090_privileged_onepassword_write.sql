-- +goose Up
-- Privileged actions: onepassword.item_create and onepassword.item_update
-- (docs/specs/privileged-actions.md), run by serve-executor with its 1Password account's write access
-- to the kubernetes vault. The executor's grants (00890) already cover them.
ALTER TABLE privileged_actions DROP CONSTRAINT privileged_actions_type_check;
ALTER TABLE privileged_actions ADD CONSTRAINT privileged_actions_type_check
    CHECK (type IN ('github.pr_merge', 'github.pr_close', 'onepassword.item_to_secret',
                    'onepassword.item_create', 'onepassword.item_update',
                    'k8s.rollout_restart', 'k8s.scale', 'k8s.delete', 'k8s.patch', 'k8s.apply',
                    'argocd.sync', 'command.kubectl', 'command.omnictl', 'command.talosctl',
                    'command.ssh', 'http.unifi', 'command.exec'));

-- +goose Down
DELETE FROM privileged_actions WHERE type IN ('onepassword.item_create', 'onepassword.item_update');
ALTER TABLE privileged_actions DROP CONSTRAINT privileged_actions_type_check;
ALTER TABLE privileged_actions ADD CONSTRAINT privileged_actions_type_check
    CHECK (type IN ('github.pr_merge', 'github.pr_close', 'onepassword.item_to_secret',
                    'k8s.rollout_restart', 'k8s.scale', 'k8s.delete', 'k8s.patch', 'k8s.apply',
                    'argocd.sync', 'command.kubectl', 'command.omnictl', 'command.talosctl',
                    'command.ssh', 'http.unifi', 'command.exec');
