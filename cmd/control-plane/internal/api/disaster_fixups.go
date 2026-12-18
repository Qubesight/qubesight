// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"net/http"
	"path"

	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/tlsmgr"
)

// Disaster recovery, after the PostgreSQL backup is restored: the new install is a single server and becomes the primary.
//
//   - If the source was a cluster, the cluster definition (nodes, virtual IP, Kafka/etcd secrets) is invalid on this install: the definition is removed (its summary
//     stays in the 'cluster_before_restore' record, it contains no secrets), the node certificate states and the DR topology derived from the cluster are deleted.
//   - The cluster node inventory (the Cluster nodes list: address, host key, "in cluster" state) belongs to the old servers and is deleted; otherwise
//     the new single server would show uninstalled/deleted servers as "in cluster" (lab, Oct 24). The nodes are added again if needed.
//   - The cluster-wide GUI certificate (the certificate browsers trust) is held as 'gui_restored_cert'; as soon as the front door is reachable, the control-plane's certificate
//     loop installs it and deletes the record (the front door may not be running yet while it is taken over from the install wizard).
//   - A restore turns off the scheduled backup (correct for a DR standby server); on disaster recovery this server is the primary, and if backup
//     was on at the source it is turned on again.
//   - Backup runs: the settings backup contains the runs that were in progress ("running") at the moment it was taken. The backup's own run being restored is closed as successful, the others are
//     closed with the note "result is not in the backup" (otherwise they would always look in progress and after 24 hours be counted as "backup not produced").

const settingGUIRestoredCert = "gui_restored_cert"

// DisasterFixReport is the summary of the post-recovery fixes.
type DisasterFixReport struct {
	ClusterRemoved bool `json:"cluster_removed"`
	// ClusterFirstBack: this server is the first node to return with its place (this name) in the cluster; the others keep their place. When the data returns the cluster job starts.
	ClusterFirstBack string   `json:"cluster_first_back,omitempty"`
	ClusterLost      []string `json:"cluster_lost,omitempty"`
	ClusterNodes     []string `json:"cluster_nodes,omitempty"`
	NodesRemoved     int      `json:"nodes_removed"`
	GUICertPending   string   `json:"gui_cert_pending,omitempty"` // parmak izi
	BackupReenabled  bool     `json:"backup_reenabled"`
	// RunsSettled: whether the restored settings backup's own run (it stood as "running" in the backup) was closed as successful (0/1).
	// RunsClosed: the other runs that were in progress when the backup was taken; their results are not in the backup.
	RunsSettled int      `json:"runs_settled"`
	RunsClosed  int      `json:"runs_closed"`
	Problems    []string `json:"problems"`
}

// RestoredBackup is the settings backup read on disaster recovery: the name, size and SHA-256 of the object in the locked store.
type RestoredBackup struct {
	Name   string
	Size   int64
	SHA256 string
	// Self: the restored server's addresses, SSH host key fingerprints and install directory (given by the install script). If the address is a full node of the cluster in the backup
	// and the cluster is not up, the server becomes the "first back" with that node's place (docs/CLUSTER.md).
	Self RestoreSelf
}

// RestoreSelf is the server returning from the backup.
type RestoreSelf struct {
	Addrs        []string
	Fingerprints []string
	InstallDir   string
}

// restoredRunError: the closing note of the runs that were in progress when the backup was taken. The backup is a snapshot of that moment; how the run ended is not in the backup.
const restoredRunError = "Bu koşu, geri dönülen ayar yedeği alınırken sürüyordu; nasıl bittiği yedekte yok. Kilitli depodaki yedek listesine bakın."

// FinishDisasterRestore adapts the restored database to the new single-server install. backupWasEnabled: true if the restore turned off the scheduled
// backup (it was on at the source). restored: the restored backup (to close the run record; if the name is empty only the others are closed).
func FinishDisasterRestore(ctx context.Context, db *sql.DB, backupWasEnabled bool, restored RestoredBackup) (DisasterFixReport, error) {
	rep := DisasterFixReport{Problems: []string{}}
	if db == nil {
		return rep, errNoDB
	}
	// The settings backup contains its own run as "running" (it was in progress when it was taken). If it is not closed it would always look in progress in the history and after 24 hours
	// be counted as failed with "backup not produced": yet it is exactly the restored backup (lab, October 25: #60 and #63).
	if name := path.Base(restored.Name); restored.Name != "" {
		res, err := db.ExecContext(ctx, `UPDATE backup_runs SET status = 'success', finished_at = COALESCE(finished_at, started_at), error = '',
			size_bytes = CASE WHEN $2 > 0 THEN $2 ELSE size_bytes END, sha256 = CASE WHEN $3 <> '' THEN $3 ELSE sha256 END,
			detail = detail || '{"restored_from": true}'::jsonb
			WHERE kind = 'postgres' AND status = 'running' AND file_name = $1`, name, restored.Size, restored.SHA256)
		if err != nil {
			rep.Problems = append(rep.Problems, "dönülen yedeğin koşusu kapatılamadı: "+err.Error())
		} else if n, _ := res.RowsAffected(); n > 0 {
			rep.RunsSettled = int(n)
		}
	}
	// No run has started on the new server yet (restore mode holds the scheduled backup): the remaining "running" records are from the source.
	if res, err := db.ExecContext(ctx, `UPDATE backup_runs SET status = 'failed', finished_at = NOW(),
		error = CASE WHEN error = '' THEN $1 ELSE error END, detail = detail || '{"interrupted": true, "outcome_unknown": true}'::jsonb
		WHERE status = 'running'`, restoredRunError); err != nil {
		rep.Problems = append(rep.Problems, "süren yedek koşuları kapatılamadı: "+err.Error())
	} else if n, _ := res.RowsAffected(); n > 0 {
		rep.RunsClosed = int(n)
	}
	firstBack, err := restoreClusterRecords(ctx, db, restored, &rep)
	if err != nil {
		return rep, err
	}
	if firstBack != "" {
		// The places in the cluster are kept: the node records (SSH connection) stay; returning nodes join with their own records.
		if _, err := db.ExecContext(ctx, `UPDATE cluster_nodes SET membership = '', job = '{}'::jsonb WHERE name <> $1`, firstBack); err != nil {
			rep.Problems = append(rep.Problems, "küme düğümü kayıtları güncellenemedi: "+err.Error())
		}
	}
	rows, err := db.QueryContext(ctx, `DELETE FROM cluster_nodes WHERE $1 = '' RETURNING name, address`, firstBack)
	if err != nil {
		rep.Problems = append(rep.Problems, "küme düğümü listesi temizlenemedi: "+err.Error())
	} else {
		listed := map[string]bool{}
		for _, n := range rep.ClusterNodes {
			listed[n] = true
		}
		for rows.Next() {
			var name, addr string
			if err := rows.Scan(&name, &addr); err != nil {
				rep.Problems = append(rep.Problems, "küme düğümü listesi okunamadı: "+err.Error())
				break
			}
			rep.NodesRemoved++
			if n := name + " (" + addr + ")"; !listed[n] {
				rep.ClusterNodes = append(rep.ClusterNodes, n)
			}
		}
		rows.Close()
	}
	// The cluster certificate (none if the source was a single server: in that case the new front door opens with its own certificate).
	res, err := db.ExecContext(ctx, `UPDATE system_settings SET key = $2, updated_at = NOW() WHERE key = $1`, settingGUIClusterCert, settingGUIRestoredCert)
	if err != nil {
		rep.Problems = append(rep.Problems, "GUI sertifikası bekletilemedi: "+err.Error())
	} else if n, _ := res.RowsAffected(); n > 0 {
		var fp string
		_ = db.QueryRowContext(ctx, `SELECT value->>'fingerprint_sha256' FROM system_settings WHERE key = $1`, settingGUIRestoredCert).Scan(&fp)
		rep.GUICertPending = fp
	}
	if backupWasEnabled {
		if _, err := db.ExecContext(ctx, `UPDATE system_settings SET value = jsonb_set(value, '{enabled}', 'true'::jsonb), updated_at = NOW() WHERE key = 'backup_config'`); err != nil {
			rep.Problems = append(rep.Problems, "zamanlanmış yedekleme yeniden açılamadı: "+err.Error())
		} else {
			rep.BackupReenabled = true
		}
	}
	return rep, nil
}

// installRestoredGUICert installs the GUI certificate held on disaster recovery (single server) to this server's front door and deletes the record.
// If it cannot be installed the record stays and the loop retries. If something changed it returns the fingerprint.
func (t *tlsAdmin) installRestoredGUICert(ctx context.Context, db *sql.DB) (string, error) {
	if db == nil {
		return "", nil
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingGUIRestoredCert).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var cc guiClusterCert
	if err := json.Unmarshal(raw, &cc); err != nil || cc.Certificate == "" || cc.KeyEnc == "" {
		_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, settingGUIRestoredCert)
		return "", errors.New("geri yüklenen GUI sertifikası kaydı bozuk: atıldı")
	}
	// If it is the product's certificate and the install's root also returned from the backup, the new certificate is issued from the same root (the root the browser trusts does not change);
	// a certificate the administrator uploaded (corporate) is installed as it is.
	if cc.Origin != tlsmgr.SourceCustom && t.ca != nil {
		if ca, err := t.ca.loadCA(ctx); err == nil && ca != nil {
			_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, settingGUIRestoredCert)
			return "", nil
		}
	}
	key, err := secrets.Decrypt(cc.KeyEnc)
	if err != nil {
		return "", errors.New("geri yüklenen GUI sertifikasının anahtarı çözülemedi (GUARDIUM_SECRET_KEY yedeğin kaynağıyla aynı değil)")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	status, _, err := t.gw.gwInstall(ctx, cc.Certificate, key)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", errors.New("ön kapı geri yüklenen GUI sertifikasını kurmadı")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, settingGUIRestoredCert); err != nil {
		return "", err
	}
	return cc.Fingerprint, nil
}
