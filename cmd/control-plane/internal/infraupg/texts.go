// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"fmt"
	"strings"
)

// OfflineArchiveName is the file name of an image in the images/ folder of the offline package (and of infra-images/): the reference with "/", ":" and "@" replaced by "_",
// ".tar.gz" (make-offline-bundle.sh writes it that way).
func OfflineArchiveName(ref string) string {
	return strings.NewReplacer("/", "_", ":", "_", "@", "_").Replace(ref) + ".tar.gz"
}

// StageHint is the way to bring the images of the infrastructure set to a server without internet access, as one sentence in each language (the text of every "no image"
// refusal ends with it): the one command of the 2.0.141 offline package, and the exact file it loads for ref.
func StageHint(ref string) Text {
	return Text{
		TR: "Çevrimdışı kurulumda: 2.0.141 çevrimdışı paketini (qubesight-<sürüm>-offline.tar.gz) sunucuda açın ve açılan dizinde ./install.sh --stage-infra-images komutunu çalıştırın (hiçbir konteynere dokunmaz; images/" + OfflineArchiveName(ref) + " dosyasını doğrulayıp yükler), sonra güncellemeyi yeniden başlatın",
		EN: "Offline: unpack the 2.0.141 offline package (qubesight-<version>-offline.tar.gz) on the server and run ./install.sh --stage-infra-images in the directory it creates (it touches no container; it verifies and loads images/" + OfflineArchiveName(ref) + "), then start the update again",
	}
}

// NoImageText is the one refusal text of "the new image of this service is not on the node and cannot be obtained" for the services of the rolling and Keeper steps (Keeper, etcd,
// Patroni): the same refusal at preview and at start. own: an image QubeSight builds itself, which is on no registry (only the staged copy, a copy from another node or the own-image
// archive can supply it). The three ways to supply the image are always named: the registry reachable from the node, ./install.sh --stage-infra-images, or the own-image archive.
func NoImageText(who, ref string, own bool) Text {
	h := StageHint(ref)
	file := OfflineArchiveName(ref)
	if own {
		return Text{TR: who + ": yeni imaj (" + ref + ") düğümde yok ve başka düğümden aktarılamıyor; bu imajı QubeSight derler, hiçbir kayıt defterinde yayımlanmaz. " + h.TR + "; ya da " + file + " arşivini düğümün <kurulum dizini>/infra-images/ klasörüne koyun (kümede tek düğüm yeter; güncelleme imajı diğer düğümlere kopyalar)",
			EN: who + ": the new image (" + ref + ") is not on the node and cannot be copied from another node; QubeSight builds this image and it is published in no registry. " + h.EN + "; or put the own-image archive " + file + " into <install dir>/infra-images/ of the node (one node of the cluster is enough; the update copies the image to the others)"}
	}
	return Text{TR: who + ": yeni imaj (" + ref + ") düğümde yok, başka düğümden aktarılamıyor ve kayıt defterinden indirilemiyor. Düğümden kayıt defterine erişimi açın (güncelleme imajı kendisi çeker) ya da imajı hazırlayın: " + h.TR + "; ya da " + file + " arşivini düğümün <kurulum dizini>/infra-images/ klasörüne koyun",
		EN: who + ": the new image (" + ref + ") is not on the node, cannot be copied from another node and cannot be pulled from the registry. Make the registry reachable from the node (the update pulls the image itself), or stage the image: " + h.EN + "; or put the archive " + file + " into <install dir>/infra-images/ of the node"}
}

// BlockText is the bilingual text of one refusal of the ClickHouse plan (shared by the cluster job and the single-node update service). single is true
// for the single-node path (the wording about nodes and the way to supply an image differs).
func BlockText(b Block, single bool) Text {
	f := func(tr, en string, args ...any) Text {
		return Text{TR: fmt.Sprintf(tr, args...), EN: fmt.Sprintf(en, args...)}
	}
	who := b.Node
	switch b.Code {
	case CHBlockUnreachable:
		return f("%s: düğüme SSH ile ulaşılamıyor", "%s: the node is not reachable over SSH", who)
	case CHBlockServerDown:
		if single {
			return f("%s: ClickHouse yanıt vermiyor; önce çalışır duruma getirin", "%s: ClickHouse does not answer; bring it up first", who)
		}
		// A node of a cluster: the text never tells a person to start the old server (two release lines apart next to each other). The warning about the other node is said only when
		// another node really runs the new version (Detail new_elsewhere): when no node does, there is nothing to mix with.
		t := f("%s: ClickHouse yanıt vermiyor; nedenini bulup giderin (docker compose logs clickhouse) ve incelemeyi yenileyin", "%s: ClickHouse does not answer; find out why (docker compose logs clickhouse), fix it and review again", who)
		if b.Detail == CHDetailNewElsewhere {
			t.TR += ". Başka bir düğüm yeni sürümde çalışırken bu düğümde eski ClickHouse sürümünü başlatmayın: birbirini desteklemeyen iki sürüm yan yana çalışır"
			t.EN += ". Do not start an old ClickHouse version on this node while another node runs the new one: two versions that do not support each other would run side by side"
		}
		return t
	case CHBlockReadonly:
		return f("%s: %s çoğaltılmış tablo salt okunur ya da Keeper oturumu kopuk", "%s: %s replicated tables are read-only or the Keeper session is lost", who, b.Detail)
	case CHBlockQueueBig:
		return f("%s: çoğaltma kuyruğu büyük (%s kayıt); boşalmasını bekleyin", "%s: the replication queue is large (%s entries); wait until it drains", who, b.Detail)
	case CHBlockQueueStuck:
		return f("%s: %s kuyruk kaydı tekrar tekrar hata veriyor; önce onarın (Küme > ClickHouse takılan kayıtlar)", "%s: %s queue entries fail repeatedly; repair them first (Cluster > stuck ClickHouse entries)", who, b.Detail)
	case CHBlockJobRunning:
		return f("%s: bir iş sürüyor (%s); bitmesini bekleyin", "%s: a job is running (%s); wait until it finishes", who, b.Detail)
	case CHBlockRestore:
		return f("%s: felaket kurtarma geri yüklemesi sürüyor", "%s: a disaster restore is in progress", who)
	case CHBlockNoImage:
		// The derived image has no registry to pull from (the qubesight namespace of a public registry is not ours to trust): it is on the server under its signed identity, in an
		// archive of infra-images/ that the signed record verifies, or on another cluster node.
		if single {
			h := StageHint(ClickHouseTargetRef)
			return Text{TR: "Yeni ClickHouse imajı (" + ClickHouseTargetRef + ") bu sunucuda yok ve imzalı kayıttan doğrulanabilecek bir arşiv bulunamadı (bu imaj kayıt defterinden indirilmez). " + h.TR + "; imajın kimliği bu sürümün imzalı kaydıyla doğrulanır",
				EN: "The new ClickHouse image (" + ClickHouseTargetRef + ") is not on this server and no archive that the signed record verifies was found (this image is not pulled from a registry). " + h.EN + "; the image's identity is verified against the signed record of this release"}
		}
		h := StageHint(ClickHouseTargetRef)
		return Text{TR: who + ": yeni imaj (" + ClickHouseTargetRef + ") düğümde yok ve başka düğümden aktarılamıyor; imaj kayıt defterinden indirilmez, imzalı kayıtla doğrulanır. " + h.TR + " (kümede tek düğüm yeter; güncelleme imajı diğer düğümlere kopyalar)",
			EN: who + ": the new image (" + ClickHouseTargetRef + ") is not on the node and cannot be copied from another node; it is not pulled from a registry and is verified against the signed record. " + h.EN + " (one node of the cluster is enough; the update copies the image to the others)"}
	case CHBlockNoRecord:
		return Text{TR: "Bu sürümün imzalı imaj kaydı (own-images.json) yok; ClickHouse imajı (" + ClickHouseTargetRef + ") doğrulanamaz, hiçbir şeye dokunulmaz. 2.0.141 imzalı yamasını uygulayın ya da çevrimdışı paketten kurun",
			EN: "This release's signed image record (own-images.json) is missing; the ClickHouse image (" + ClickHouseTargetRef + ") cannot be verified and nothing is touched. Apply the signed 2.0.141 patch or install from the offline package"}
	case CHBlockLowDisk:
		return f("%s: veri diskinde yer az (%s)", "%s: low free space on the data disk (%s)", who, b.Detail)
	case CHBlockNoAVX2:
		return f("%s: işlemci AVX2 desteklemiyor; ClickHouse 26.6 ve sonrası varsayılan x86 derlemesi AVX2 ister", "%s: the CPU has no AVX2; the default x86 build of ClickHouse 26.6 and later requires it", who)
	case CHBlockKeeper:
		return f("%s: Keeper çoğunluğu sağlıklı değil", "%s: the Keeper quorum is not healthy", who)
	case CHBlockOtherDiff:
		return f("%s: düğüm dosyalarında ClickHouse dışında bekleyen değişiklik var (%s); önce Platform → Sistem ve Küme → Küme → \"Düğüm dosyalarını yeniden üret\" ile uygulayın (bir yamadan sonra gerekir; iş bitince yaklaşık bir dakika bekleyip yeniden inceleyin)", "%s: the node files have other pending changes (%s); apply them first with Platform → System and cluster → Cluster → \"Re-render node files\" (needed after a patch; when it has finished wait about a minute and review again)", who, b.Detail)
	case CHBlockFinalQueue:
		// Detail: count|table|part|source (FinalQueueDetail)
		d := strings.SplitN(b.Detail, "|", 4)
		for len(d) < 4 {
			d = append(d, "")
		}
		if d[1] == "" {
			return f("%s: ClickHouse bütün düğümlerde hedef sürümde, ama güncellemenin son kuyruk denetimi geçmiyor: %s kuyruk kaydı tekrar tekrar hata veriyor; önce onarın (Küme > ClickHouse takılan kayıtlar)",
				"%s: ClickHouse is on the target version on every node, but the final queue check of the update does not pass: %s queue entries fail repeatedly; repair them first (Cluster > stuck ClickHouse entries)", who, d[0])
		}
		return f("%s: ClickHouse bütün düğümlerde hedef sürümde, ama güncellemenin son kuyruk denetimi geçmiyor: %s tablosunun %s parçası (%s kopyasından) tekrar tekrar alınamıyor (%s kayıt); önce onarın (Küme > ClickHouse takılan kayıtlar)",
			"%s: ClickHouse is on the target version on every node, but the final queue check of the update does not pass: table %s, part %s (from replica %s) still fails repeatedly (%s entries); repair it first (Cluster > stuck ClickHouse entries)", who, d[1], d[2], d[3], d[0])
	case CHBlockMixedUnknown:
		return f("%s: ClickHouse sürümü okunamadı", "%s: the ClickHouse version could not be read", who)
	case CHBlockVersionAhead:
		return f("%s: sunucu (%s) hedeften daha yeni", "%s: the server (%s) is newer than the target", who, b.Detail)
	case CHBlockUnsupportedUp:
		return f("%s: %s hattından doğrudan yükseltme desteklenmiyor", "%s: upgrading directly from the %s line is not supported", who, b.Detail)
	case CHBlockNeedConfirm:
		switch b.Detail {
		case "downtime":
			return f("Onay gerekli: ClickHouse tüm düğümlerde durdurulacak, güncelleme sürerken log veritabanı ve arayüz verisi yanıt vermez (olaylar kaynakta bekler, kaybolmaz)",
				"Confirmation required: ClickHouse will be stopped on every node; the log database and the dashboards do not answer during the update (events wait at the source and are not lost)")
		case "single_node":
			return f("Onay gerekli: tek sunucu; ClickHouse durdurulurken log veritabanı yanıt vermez, olaylar kaynakta bekler (kaybolmaz)",
				"Confirmation required: single server; the log database does not answer while ClickHouse is stopped, events wait at the source (they are not lost)")
		default:
			return f("Onay gerekli: yeni sürüm veri dizinini açtıktan sonra eski sürüme dönülemez; önce yedek aldığınızı onaylayın",
				"Confirmation required: after the new version has opened the data directory there is no way back to the old version; confirm that you have a backup")
		}
	}
	return f("%s: %s", "%s: %s", who, b.Code)
}

// NoteText is the bilingual text of a note of the plan (facts for the preview that are not refusals).
func NoteText(code string, p CHPlan) Text {
	switch code {
	case "all_stop":
		return Text{
			TR: fmt.Sprintf("Mevcut sürüm (%s) ile hedef (%s) arasında %d ay var; ClickHouse bu aralıkta iki sürümün birlikte çalışmasını desteklemez. Bu yüzden önce tüm düğümler durdurulur, sonra sırayla yeni sürümle açılır (kesinti vardır, veri kaybı yoktur).", p.From.String(), p.To.String(), p.GapMonths),
			EN: fmt.Sprintf("The installed version (%s) and the target (%s) are %d months apart; ClickHouse does not support running the two side by side across that gap. Every node is therefore stopped first and then started on the new version one after the other (there is an outage, no data is lost).", p.From.String(), p.To.String(), p.GapMonths)}
	case "resume":
		up, stopped := strings.Join(p.ResumeUp, ", "), strings.Join(p.Plan.Stopped, ", ")
		return Text{
			TR: fmt.Sprintf("Önceki güncelleme yarıda kalmış: %s yeni sürümde (%s) çalışıyor, %s eski sürümde durdurulmuş halde kalmış. Eski sürüm hiçbir düğümde başlatılmaz: %s yeni sürüme taşınır (yeni tanım, sağlık kapısı, kayıt) ve hepsi bitince son kuyruk denetimi çalışır. Durdurulmuş düğümler bu sürede kapalı kalır; veri kaybı yoktur.", up, p.To.String(), stopped, stopped),
			EN: fmt.Sprintf("An earlier update stopped half-way: %s already runs the new version (%s), %s was left stopped on the old version. The old version is not started on any node: %s is brought up on the new version (new definition, health gate, record) and the final queue check runs when all are done. The stopped nodes stay down meanwhile; no data is lost.", up, p.To.String(), stopped, stopped)}
	case "image_refresh":
		return Text{
			TR: "ClickHouse sürümü aynı kalır (" + p.To.String() + "); yalnızca imaj değişir (satıcı imajı yerine glibc güvenlik güncellemesi içeren QubeSight imajı). Veri dizinini aynı sürüm açar, bu yüzden eski sürüme dönüş onayı gerekmez; yeni imaj başarısız olursa eski imaj geri konur.",
			EN: "The ClickHouse version stays the same (" + p.To.String() + "); only the image changes (the vendor image is replaced by the QubeSight image with the glibc security update). The same version opens the data directory, so no \"no way back\" confirmation is needed; if the new image fails the old image is put back."}
	case "no_downgrade":
		return Text{
			TR: "Yeni sürüm veri dizinini açtıktan sonra eski sürüme dönüş desteklenmez. Yeni sürüm veriyi açmadan başarısız olursa eski sürüm geri konur; açıldıktan sonra iş durur ve ne yapılacağı yazılır.",
			EN: "Going back to the old version is not supported once the new version has opened the data directory. If the update fails before the new version opened it, the old version is put back; afterwards the job stops and says what to do."}
	}
	return Text{TR: code, EN: code}
}

// UnhealthyPatchConfirmText is the confirmation the administrator gives to apply a signed patch while an infrastructure service is not healthy because its
// "Update infrastructure" run failed or was left unfinished (service: the container name, "metadata-db" for the PostgreSQL of a single server). It names the risk.
func UnhealthyPatchConfirmText(service string) Text {
	return Text{
		TR: service + " sağlıklı değil ve “Altyapıyı güncelle” işi başarısız veya yarım kalmış. Yamayı şimdi uygulamak mümkündür (düzeltme çoğu zaman yamanın içindedir) ama risklidir: yama ürün servislerini yeniden başlatır ve sağlık denetimleri bu bozuk servis yüzünden geçmeyebilir; bu durumda yama kendiliğinden geri alınır. Bozuk servis veri taşıyorsa (olay kuyruğu, veritabanı) yamanın yeniden başlatmaları işlenmemiş olayları bekletebilir. Yalnızca bozuk servisi bu yamayla düzeltmeyi bilerek istiyorsanız onaylayın; aksi halde önce “Altyapıyı güncelle” ekranından işi sürdürün.",
		EN: service + " is not healthy and its \"Update infrastructure\" run failed or was left unfinished. Applying the patch now is possible (the fix is often in the patch) but risky: the patch restarts product services and its health checks may not pass because of this broken service, in which case the patch rolls itself back. If the broken service carries data (the event queue, the database), the restarts of the patch can hold unprocessed events back. Confirm only if you knowingly want this patch to fix the broken service; otherwise continue the job from \"Update infrastructure\" first.",
	}
}
