// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/vectorup"
)

// ConfirmText is the sentence of one confirmation ("<service>:<code>") the administrator ticks.
func ConfirmText(key string) Text {
	switch key {
	case "clickhouse:downtime":
		return Text{TR: "ClickHouse tüm düğümlerde durdurulacak; güncelleme sürerken log veritabanı ve panolar yanıt vermez (olaylar kaynakta bekler, kaybolmaz)", EN: "ClickHouse will be stopped on every node; the log database and the dashboards do not answer meanwhile (events wait at the source and are not lost)"}
	case "clickhouse:single_node":
		return Text{TR: "Tek sunucu olduğunu onaylıyorum: ClickHouse dönene dek panolar ve aramalar durur, olaylar kaynakta bekler", EN: "I confirm this is a single server: dashboards and searches stop until ClickHouse is back, events wait at the source"}
	case "clickhouse:no_rollback":
		return Text{TR: "Yeni ClickHouse veri dizinini açtıktan sonra eski sürüme dönüş olmadığını anlıyorum; yedeğim var", EN: "I understand there is no way back to the old ClickHouse once the new one has opened the data directory; I have a backup"}
	case "redpanda:downtime":
		return Text{
			TR: "Kenarda log kabulünün ve işlemenin dakikalarca duracağını kabul ediyorum. Sanal IP'li kümede Vector durunca sanal IP her iki düğümden de kalkar: arayüze sanal IP üzerinden de ulaşılamaz (düğümlerin kendi adresleri açık kalır); Filebeat ve syslog göndericileri bağlantı hatası alıp yeniden dener, olaylar kaynakta ve Vector disk tamponunda bekler. Sanal IP yoksa (tek sunucu, düğüm başına tek adres, yük dengeleyici) kapıyı işin kendisi kapatır: aracının dışa açık Kafka portu 127.0.0.1'e alınır (eski aracı bir kez, birkaç saniye için yeniden başlatılır), yeni araç da kurulum bitene dek kapalı kalır; Filebeat'i elle durdurmanız gerekmez, gönderici bağlantı reddi alır, geri çekilip yeniden dener ve olaylar kaynakta bekler. Sanal IP'li kümede eski araçlara dokunulmaz, yeni araçlar yine kapalı başlar. Yazmaya devam eden bir gönderici kalırsa (sunucunun kendisinde çalışan) iş hiçbir şeyi kaybetmeden durur. Yetki geri alınmaz. Bağlantının koptuğu anda yoldaki düz TCP syslog satırları kaybolabilir; UDP syslog dinleyicisi yoktur",
			EN: "I accept that log acceptance and processing stop for minutes. On a cluster with a virtual IP the address leaves both nodes once Vector stops: the GUI is not reachable through the virtual IP either (the nodes' own addresses stay up); Filebeat and syslog senders get a connection error and retry, events wait at the source and in Vector's disk buffer. Without a virtual IP (a single server, one address per node, a load balancer) the job closes the door itself: the broker's outside Kafka port is republished on 127.0.0.1 (the old broker is restarted once, for a few seconds) and the new broker stays closed until it is fully set up; you do not stop Filebeat by hand, the sender gets a refused connection, backs off and retries, and its events wait at the source. On a cluster with a virtual IP the old brokers are left alone and the new ones still start closed. If a sender that runs on the server itself keeps writing, the job stops with nothing lost. No permission is taken away. Plain TCP syslog lines in flight when the connection is cut can be lost; there is no UDP syslog listener",
		}
	case "vector:gap":
		return Text{
			TR: "Tek sunucu: Vector değişirken log girişi yaklaşık 7-10 saniye dinlemez (2.0.141 AWS testinde ölçüldü). Eski Vector önce durdurulur, disk tamponundaki olay sayısı okunur ve yeni Vector aynı sayıyı bulmalıdır; bulamazsa eski Vector geri konur: tamponda bekleyen olaylar kaybolmaz. Kaybolabilecekler (ölçülen): (1) bağlantıyı açık tutan TCP göndericiler, bağlantının kesildiği anda yoldaki satırlar (saniyede 1000 olayda 4 denemede 2, 3, 3 ve 20 olay; değişiklikten önce 88); (2) sunucunun kendisinde 127.0.0.1 ya da kendi adresi üzerinden 5140 portuna her mesajda yeni bağlantı açan programlar: yaklaşık 5-7,5 saniyede gönderdikleri her şey (saniyede 40 olayda 200 ile 350 olay). Başka makinedeki ve reddedilince yeniden deneyen göndericiler bir şey kaybetmedi (3.800 ve 5.500 olayda 0). Düz TCP syslog onay vermez, bu yüzden bu iki durum gönderen tarafta kapatılamaz. UDP syslog dinleyicisi yoktur",
			EN: "Single server: log intake does not listen for about 7-10 seconds while Vector is swapped (measured in the 2.0.141 AWS test). The old Vector is stopped first, the number of events in its disk buffer is read and the new Vector must find the same number; if it does not, the old Vector is put back: events waiting in the buffer are not lost. What can be lost (measured): (1) TCP senders that keep one connection open: the lines in flight at the moment the connection is cut (at 1,000 events per second: 2, 3, 3 and 20 events in four runs; 88 before this change); (2) programs on the server itself that open a new connection per message to port 5140 through 127.0.0.1 or the server's own address: everything they send in about 5-7.5 seconds (200 to 350 events at 40 per second). Senders on other machines that retry after a refused connection lost nothing (0 of 3,800 and 0 of 5,500 events). Plain TCP syslog has no acknowledgement, so these two cases cannot be closed on the receiving side. There is no UDP syslog listener",
		}
	}
	svc, code, _ := strings.Cut(key, ":")
	return Text{TR: svc + ": " + code, EN: svc + ": " + code}
}

// SuiteBlock builds the bilingual refusal of a service-level code that the per-service plans share. Codes of a service's own plan are turned into texts
// by that plan (BlockText for ClickHouse, the Vector and Redpanda texts below).
func SuiteBlock(node, code, detail string, tr, en string) BlockView {
	return BlockView{Node: node, Code: code, Detail: detail, TR: tr, EN: en}
}

// VectorBlockText is the refusal text of a Vector plan code (internal/vectorup block codes).
func VectorBlockText(node, code, detail string) Text {
	who := node
	if who == "" {
		who = "Vector"
	}
	switch code {
	case "unreachable":
		return Text{TR: who + ": düğüme ulaşılamıyor", EN: who + ": the node is not reachable"}
	case "compose_not_understood":
		return Text{TR: who + ": docker-compose.yml'deki vector tanımı anlaşılamadı (" + detail + "); dosyanıza dokunulmadı. Tanımı rehberdeki örneğe uygun hale getirin.", EN: who + ": the vector definition in docker-compose.yml was not understood (" + detail + "); your file was not touched. Bring the definition in line with the example in the guide."}
	case "newer_than_target":
		return Text{TR: who + ": Vector (" + detail + ") hedeften daha yeni", EN: who + ": Vector (" + detail + ") is newer than the target"}
	case "config_invalid":
		return Text{TR: who + ": yeni Vector yapılandırmanızı kabul etmiyor (vector validate); hiçbir şey değiştirilmedi: " + detail, EN: who + ": the new Vector rejects your configuration (vector validate); nothing was changed: " + detail}
	case "config_not_rendered":
		return Text{TR: who + ": bu sürümün Vector yapılandırması çizilemedi ya da yazılamadı (" + detail + "); hiçbir şey değiştirilmedi. Veritabanına (PostgreSQL) ulaşıldığından emin olup yeniden deneyin", EN: who + ": the Vector configuration of this release could not be rendered or written (" + detail + "); nothing was changed. Make sure the database (PostgreSQL) is reachable and try again"}
	case "no_image":
		h := StageHint(VectorTargetRef)
		t := Text{TR: "Yeni Vector imajı (" + VectorTargetRef + ") bu düğümde yok ve kayıt defterine ulaşılamıyor. " + h.TR, EN: "The new Vector image (" + VectorTargetRef + ") is not on this node and the registry is not reachable. " + h.EN}
		if detail != "" && detail != VectorTargetRef { // the delivery itself failed: say why instead of guessing at the network
			t.TR += " Ayrıntı: " + detail
			t.EN += " Detail: " + detail
		}
		return t
	case "confirm_gap":
		return Text{TR: "Onay gerekli: tek sunucu; Vector değişirken log girişi birkaç saniye dinlemez", EN: "Confirmation required: single server; log intake does not listen for a few seconds while Vector is swapped"}
	case "no_holder":
		return Text{TR: "Sanal IP'yi tutan düğüm bulunamadı; önce keepalived'i denetleyin", EN: "No node holds the virtual IP; check keepalived first"}
	case "many_holders":
		return Text{TR: "Sanal IP birden çok düğümde görünüyor; önce keepalived'i denetleyin", EN: "The virtual IP is on more than one node; check keepalived first"}
	case "not_fit":
		return Text{TR: who + ": düğüm sanal IP'yi devralmaya hazır değil (log girişi portu kabul etmiyor ya da ağ geçidi yanıt vermiyor). Bir yamadan ya da \"Düğüm dosyalarını yeniden üret\" işleminden hemen sonra düğümün servisleri yeniden başlar ve yaklaşık bir dakika yanıt vermez: bekleyip yeniden inceleyin; bir dakika sonra da sürüyorsa düğümü onarın", EN: who + ": the node is not fit to take the virtual IP (the intake port does not accept or the gateway does not answer). Right after a patch or \"Re-render node files\" the node's services restart and do not answer for about a minute: wait and review again; if it is still so after a minute, repair the node"}
	case "peer_not_ready":
		return Text{TR: who + ": önceki adımdaki düğüm henüz sağlıklı değil: " + detail, EN: who + ": the node of the previous step is not healthy yet: " + detail}
	case "buffer_not_empty":
		return Text{TR: who + ": Vector'ün Kafka çıkış tamponu boşalmadı (" + detail + "); Kafka'nın sağlıklı olduğundan emin olup yeniden deneyin", EN: who + ": the Vector Kafka output buffer did not drain (" + detail + "); make sure Kafka is healthy and try again"}
	case "buffer_stalled":
		return Text{TR: who + ": Vector'ün Kafka çıkış tamponu azalmıyor (" + detail + "); Kafka'yı denetleyin", EN: who + ": the Vector Kafka output buffer is not going down (" + detail + "); check Kafka"}
	case "kafka_down":
		return Text{TR: who + ": Kafka'ya ulaşılamıyor, tampon boşalamaz (" + detail + "); önce Redpanda'yı düzeltin", EN: who + ": Kafka is not reachable, the buffer cannot drain (" + detail + "); fix Redpanda first"}
	case "depth_unreadable":
		return Text{TR: who + ": Vector'ün tampon derinliği okunamadı; Vector sağlıklı değil", EN: who + ": the Vector buffer depth could not be read; Vector is not healthy"}
	}
	return Text{TR: who + ": " + code + " " + detail, EN: who + ": " + code + " " + detail}
}

// RedpandaBlockText is the refusal text of a Redpanda plan code (internal/rpupgrade block codes).
func RedpandaBlockText(node, code, detail string) Text {
	who := node
	if who == "" {
		who = "Redpanda"
	}
	switch code {
	case "no_nodes":
		return Text{TR: "Redpanda aracısı bulunamadı", EN: "No Redpanda broker was found"}
	case "bad_target", "bad_version", "target_not_newer":
		return Text{TR: who + ": sürüm okunamadı ya da hedef daha yeni değil (" + detail + ")", EN: who + ": the version could not be read or the target is not newer (" + detail + ")"}
	case "unreachable":
		return Text{TR: who + ": düğüme ulaşılamıyor", EN: who + ": the node is not reachable"}
	case "not_running":
		return Text{TR: who + ": Redpanda çalışmıyor; önce çalışır duruma getirin", EN: who + ": Redpanda is not running; bring it up first"}
	case "cluster_unhealthy":
		return Text{TR: "Redpanda kümesi sağlıklı değil (rpk cluster health); önce düzeltin", EN: "The Redpanda cluster is not healthy (rpk cluster health); fix it first"}
	case "group_unreadable":
		return Text{TR: "İşleyicinin tüketici grubu okunamadı; log hattı çalışıyor olmalı", EN: "The worker's consumer group could not be read; the log pipeline must be running"}
	case "no_image":
		h := StageHint(RedpandaTargetRef)
		return Text{TR: who + ": yeni Redpanda imajı (" + RedpandaTargetRef + ") yok ve başka düğümden aktarılamıyor ya da indirilemiyor. " + h.TR, EN: who + ": the new Redpanda image (" + RedpandaTargetRef + ") is not available and cannot be copied from another node or downloaded. " + h.EN}
	case "confirm_downtime":
		return Text{TR: "Onay gerekli: kenarda log kabulü ve işleme dakikalarca duracak", EN: "Confirmation required: log acceptance and processing stop for minutes"}
	case "mixed_generations":
		return Text{TR: "Aracılar farklı sürümlerde (" + detail + "); yarım kalmış bir iş varsa aynı iş yeniden başlatılarak sürdürülür", EN: "The brokers run different versions (" + detail + "); an interrupted job is continued by starting the same job again"}
	case "advertise_drift":
		parts := append(strings.SplitN(detail, "|", 3), "", "", "")
		running, defined, why := parts[0], parts[1], parts[2]
		reason := Text{TR: "kümede en az üç aracı olmalı (bir aracı kapanınca çoğunluk kalmalı)", EN: "the cluster needs at least three brokers (the quorum must survive one broker down)"}
		if why == "health" {
			reason = Text{TR: "küme sağlıklı olmalı", EN: "the cluster must be healthy"}
		}
		return Text{TR: who + ": çalışan aracı dış göndericilere " + running + " adresini duyuruyor ama tanımı " + defined + " diyor (düğümün adresi sanal IP'nin yerine). Dış göndericiler sanal IP'den geçmeden doğrudan bu aracıya bağlanabilir ve giriş kapatılamaz. İş önce bu aracıyı tanımına göre yeniden oluşturur, ama bunun için " + reason.TR + "; hiçbir düğüme dokunulmadı. Kümeyi sağlıklı hâle getirin ya da aracıyı elle tanımına göre yeniden oluşturun (docker compose up -d --force-recreate redpanda), sonra işi yeniden başlatın",
			EN: who + ": the running broker advertises " + running + " to outside senders but its definition says " + defined + " (the node address instead of the virtual IP). Outside senders can connect straight to this broker without passing the virtual IP, and intake cannot be closed. The job first recreates this broker from its definition, which needs " + reason.EN + "; no node was touched. Make the cluster healthy or recreate the broker by hand from its definition (docker compose up -d --force-recreate redpanda), then start the job again"}
	case "data_dir":
		return Text{TR: "Redpanda veri dizini kurulum dizininin dışında (" + detail + "); güncelleme servisi onu yeniden adlandıramaz. Veri dizinini kurulum dizininin altına taşıyın ya da rehberdeki elle yolu izleyin", EN: "The Redpanda data directory is outside the install directory (" + detail + "); the update service cannot rename it. Move the data directory under the install directory or follow the manual path in the guide"}
	case "external":
		return Text{TR: "Redpanda bu kurulumun dışında çalışıyor (" + detail + "); QubeSight onu güncellemez", EN: "Redpanda runs outside this installation (" + detail + "); QubeSight does not update it"}
	case "no_secrets":
		return Text{TR: "Kafka kimlik doğrulama parolaları .env dosyasında okunamadı; aracıyı yeniden kurmak kullanıcıları ve ACL'leri yeniden yazar, bu yüzden durduruldu", EN: "The Kafka authentication passwords could not be read from .env; replacing the broker re-creates users and ACLs, so the job refuses"}
	case "worker_missing":
		return Text{TR: "İşleyici (worker) konteyneri bulunamadı", EN: "The worker container was not found"}
	case "script_old":
		return Text{TR: "Kafka kimlik doğrulama betiği (pipeline/redpanda/kafka-auth.sh) bu sürümün konu şeklini taşımıyor; önce uygulamayı 2.0.141'e güncelleyin", EN: "The Kafka authentication script (pipeline/redpanda/kafka-auth.sh) does not carry this release's topic-shape support; update the application to 2.0.141 first"}
	case "rolling_unproven":
		return Text{TR: "Bu sürüm farkı sıralı (rolling) yükseltme gerektiriyor; bu derlemede otomatik değil. Rehberdeki elle yolu izleyin", EN: "This version difference calls for a rolling upgrade, which is not automated in this build. Follow the manual path in the guide"}
	}
	return Text{TR: who + ": " + code + " " + detail, EN: who + ": " + code + " " + detail}
}

// AssistantBlockText is the refusal text of the assistant driver's codes.
func AssistantBlockText(code, detail string) Text {
	switch code {
	case "no_release_block":
		return Text{TR: "Bu sürümün asistan başlatma betiği (docker-compose.yml'deki assistant tanımı) alınamadı; önce uygulamayı 2.0.141'e güncelleyin", EN: "This release's assistant start script (the assistant definition in docker-compose.yml) is not available; update the application to 2.0.141 first"}
	case "block_not_ours":
		return Text{TR: "docker-compose.yml'deki assistant tanımı QubeSight'ın bilinen başlatma betiğine benzemiyor (" + detail + "); dosyanıza dokunulmadı. Elle yol: ./install.sh --update-assistant", EN: "The assistant definition in docker-compose.yml does not look like QubeSight's known start script (" + detail + "); your file was not touched. By hand: ./install.sh --update-assistant"}
	}
	return Text{TR: "asistan: " + code + " " + detail, EN: "assistant: " + code + " " + detail}
}

// PostgresBlockText is the refusal text of the single-server PostgreSQL step.
func PostgresBlockText(code, detail string) Text {
	switch code {
	case "no_image":
		h := StageHint(MetadataDBTargetRef)
		return Text{TR: "Yeni PostgreSQL imajı (" + MetadataDBTargetRef + ") bu sunucuda yok ve imzalı kayıttan doğrulanabilecek bir arşiv bulunamadı. " + h.TR, EN: "The new PostgreSQL image (" + MetadataDBTargetRef + ") is not on this server and no archive that the signed record verifies was found. " + h.EN}
	case "no_record":
		return Text{TR: "Bu sürümün imzalı imaj kaydı (own-images.json) yok; PostgreSQL imajı doğrulanamaz, hiçbir şeye dokunulmaz. 2.0.141 imzalı yamasını uygulayın ya da çevrimdışı paketten kurun", EN: "This release's signed image record (own-images.json) is missing; the PostgreSQL image cannot be verified and nothing is touched. Apply the signed 2.0.141 patch or install from the offline package"}
	case "not_running":
		return Text{TR: "metadata-db konteyneri çalışmıyor; önce başlatın (docker compose up -d metadata-db), sonra güncelleyin", EN: "The metadata-db container is not running; start it first (docker compose up -d metadata-db), then update"}
	case "compose_not_ours":
		return Text{TR: "docker-compose.yml'deki metadata-db tanımında image satırı sabit bir ad değil (" + detail + "); dosyanıza dokunulmadı. Elle: image satırını " + MetadataDBTargetRef + " yapın ve docker compose up -d metadata-db", EN: "The image line of metadata-db in docker-compose.yml is not a literal name (" + detail + "); your file was not touched. By hand: set the image line to " + MetadataDBTargetRef + " and run docker compose up -d metadata-db"}
	case "journal":
		return Text{TR: "Yarım kalmış bir PostgreSQL güncellemesi var (" + detail + "); update servisi açılışta onu bitirir ya da geri alır, sonra yeniden deneyin", EN: "An unfinished PostgreSQL update exists (" + detail + "); the update service finishes or rolls it back at start, then try again"}
	}
	return Text{TR: "PostgreSQL: " + code + " " + detail, EN: "PostgreSQL: " + code + " " + detail}
}

// HelpersBlockText is the refusal text of the single-server helper-image step.
func HelpersBlockText(code, detail string) Text {
	switch code {
	case "no_image":
		// the hint names the archive of the image the text is about (alpine since the alpine data-init helper is in the offline infrastructure set)
		ref := detail
		if ref == "" {
			ref = RestoreDBTargetRef
		}
		h := StageHint(ref)
		return Text{TR: "Yeni yardımcı imajı (" + detail + ") bu sunucuda yok ve doğrulanabilecek bir arşiv bulunamadı. " + h.TR, EN: "The new helper image (" + detail + ") is not on this server and no archive that can be verified was found. " + h.EN}
	case "no_record":
		return Text{TR: "Bu sürümün imzalı imaj kaydı (own-images.json) yok; restore-db imajı doğrulanamaz, hiçbir şeye dokunulmaz", EN: "This release's signed image record (own-images.json) is missing; the restore-db image cannot be verified and nothing is touched"}
	case "restore_running":
		return Text{TR: "Geri yükleme veritabanında etkin bir iş var; geri yükleme bitince yeniden deneyin", EN: "The restore database has an active job; try again when the restore is finished"}
	case "compose_not_ours":
		return Text{TR: "docker-compose.yml'deki " + detail + " tanımının image satırı sabit bir ad değil; dosyanıza dokunulmadı", EN: "The image line of " + detail + " in docker-compose.yml is not a literal name; your file was not touched"}
	}
	return Text{TR: "yardımcı imajlar: " + code + " " + detail, EN: "helper images: " + code + " " + detail}
}

// ClusterBlockText is the refusal text of the cluster-only codes of the suite (the cluster side, internal/api/infra_suite_ee.go).
func ClusterBlockText(id ServiceID, code, detail string) Text {
	switch code {
	case "cluster_not_automated":
		switch id {
		case SvcRedpanda:
			return Text{TR: "Redpanda'nın kümede (çok düğümlü) güncellenmesi bu derlemede ekrandan yapılmıyor: çoğaltılmış broker grubunun sıralı yükseltmesi sınanmadı. Rehberdeki elle yolu izleyin (broker başına tek tek, çoğunluk korunarak)", EN: "Updating Redpanda on a cluster (several nodes) is not done from the screen in this build: the rolling upgrade of the replicated broker group is not proven. Follow the manual path in the guide (one broker at a time, quorum kept)"}
		case SvcVector:
			return Text{TR: "Vector'un kümede güncellenmesi bu derlemede ekrandan yapılmıyor: düğümler arası yürütücü henüz laboratuvarda kanıtlanmadı. Rehberdeki elle yolu izleyin (düğüm başına tek tek, sanal IP'yi taşıyan en son)", EN: "Updating Vector on a cluster is not done from the screen in this build: the node-to-node executor is not yet proven on the lab. Follow the manual path in the guide (one node at a time, the virtual IP holder last)"}
		}
		return Text{TR: "Bu servis kümede bu derlemede ekrandan güncellenmiyor", EN: "This service is not updated from the screen on a cluster in this build"}
	case "keeper_tls":
		return Text{TR: "Keeper TLS kapalı: Keeper güncellemesi karşılıklı TLS ister. Önce control-plane -cluster-tls-keeper komutunu çalıştırın", EN: "Keeper TLS is off: the Keeper update needs mutual TLS. Run control-plane -cluster-tls-keeper first"}
	case "keeper_quorum":
		return Text{TR: "Keeper çoğunluğu sağlıklı değil: hiçbir üyeye dokunulmaz. Önce Keeper üyelerini onarın", EN: "The Keeper quorum is not healthy: no member is touched. Repair the Keeper members first"}
	case "busy":
		// detail (optional): "kind|unix seconds|source" per running job, joined by ";" (the control plane reads the locks, see busyDetail)
		if tr, en := busyJobsText(detail); tr != "" {
			return Text{TR: "Kümede başka bir iş sürüyor: " + tr + "; bitmesini bekleyin", EN: "Another job is running on the cluster: " + en + "; wait until it finishes"}
		}
		return Text{TR: "Kümede başka bir iş sürüyor: bitmesini bekleyin", EN: "Another job is running on the cluster: wait until it finishes"}
	case "no_image":
		// detail: "<node>|<image reference>|own" ("own": an image QubeSight builds itself); the same text at preview and at start
		parts := strings.Split(detail, "|")
		for len(parts) < 3 {
			parts = append(parts, "")
		}
		return NoImageText(parts[0], parts[1], parts[2] == "own")
	case "node_unreachable":
		return Text{TR: detail + ": düğüme SSH ile ulaşılamıyor; imajın var olup olmadığı denetlenemedi", EN: detail + ": the node cannot be reached over SSH; the image could not be checked"}
	case "minio_cold_mismatch":
		return Text{TR: "Tanıktaki arşiv etkin ama soğuk katman onu kullanmıyor (taşıma yarım kalmış olabilir): kapı yanlış depoyu sınardı. Önce taşımayı bitirin ya da geri alın", EN: "The archive on the witness is active but the cold tier does not use it (a move may be half done): the gate would test the wrong store. Finish or roll back the move first"}
	case "minio_restore":
		return Text{TR: "Bir Guardium geri yüklemesi sürüyor: kilitli depo yükseltmesi sonra yapılır", EN: "A Guardium restore is running: the locked-store upgrade is done afterwards"}
	case "minio_not_running":
		return Text{TR: detail + ": arşiv konteyneri çalışmıyor; yükseltme çalışan depoyla karşılaştırma yapar. Önce eski sürümle ayağa kaldırın", EN: detail + ": the archive container is not running; the upgrade compares against the running store. Bring it up with the old version first"}
	case "minio_unreachable":
		return Text{TR: detail + ": düğüme SSH ile bağlanılamadı", EN: detail + ": the node cannot be reached over SSH"}
	case "minio_compose":
		return Text{TR: detail + ": düğümün compose dosyası okunamadı ya da çizilemedi", EN: detail + ": the node's compose file could not be read or rendered"}
	case "minio_ssh":
		return Text{TR: "Kasa sunucusuna (" + detail + ") ürünün SSH anahtarıyla bağlanılamadı. Ayarlar > Soğuk katman > \"Kasayı yükselt\" ekranından bir kez parola ile yetkilendirerek yükseltin", EN: "The vault server (" + detail + ") cannot be reached with the product's SSH key. Upgrade it from Settings > Cold tier > \"Upgrade vault\" and authorise once with a password"}
	case "patroni_single":
		return Text{TR: "PostgreSQL grubunda tek üye var: devredilecek kopya olmadığından Patroni'yi yeniden başlatmak PostgreSQL'i durdurur. Adım hiçbir şeye dokunmaz", EN: "The PostgreSQL group has a single member: with no replica to hand over to, restarting Patroni would stop PostgreSQL. The step touches nothing"}
	case "patroni_members":
		return Text{TR: "Patroni grubu tam değil (eksik üye: " + detail + "): önce grubu onarın", EN: "The Patroni group is not complete (missing member: " + detail + "): repair the group first"}
	case "patroni_no_leader":
		return Text{TR: "Patroni grubunda tam olarak bir lider yok: önce lideri onarın (patronictl list)", EN: "The Patroni group does not have exactly one leader: repair the leader first (patronictl list)"}
	case "patroni_paused":
		return Text{TR: "Patroni grubu duraklatılmış (pause): otomatik yük devri kapalıyken yükseltme yapılmaz. Önce patronictl resume", EN: "The Patroni group is paused: no upgrade is done while automatic failover is off. Run patronictl resume first"}
	case "patroni_scheduled":
		return Text{TR: "Zamanlanmış bir Patroni lider devri var: önce vazgeçin ya da bitmesini bekleyin", EN: "A scheduled Patroni switchover exists: cancel it or wait for it first"}
	case "patroni_state":
		return Text{TR: "Bir Patroni üyesi sağlıklı çalışmıyor (" + detail + "): önce onarın", EN: "A Patroni member is not running healthily (" + detail + "): repair it first"}
	case "patroni_lag":
		return Text{TR: detail + " kopyası gecikmeli ya da gecikmesi bilinmiyor (1 MiB'tan fazla): güvenli bir devir hedefi değil. Kopya yetişince yeniden deneyin", EN: "Replica " + detail + " is lagging or its lag is unknown (more than 1 MiB): not a safe switchover target. Try again when it has caught up"}
	case "patroni_timeline":
		return Text{TR: "Patroni üyelerinin zaman çizgisi (timeline) aynı değil: yakın zamanda yük devri olmuş ya da bir üye ayrışmış olabilir. Önce kümeyi inceleyin", EN: "The Patroni members are not on one timeline: a failover happened recently or a member diverged. Inspect the group first"}
	case "patroni_nosync":
		return Text{TR: "Senkron kip açık ama senkron kopya yok: Patroni lider devrini reddeder. Kopyanın senkron olmasını bekleyin", EN: "Synchronous mode is on but there is no synchronous standby: Patroni would refuse the switchover. Wait for the replica to become synchronous"}
	case "patroni_rest":
		return Text{TR: "Patroni REST uygulamasından durum okunamadı: " + detail, EN: "The state could not be read from the Patroni REST API: " + detail}
	case "etcd_members":
		return Text{TR: "etcd üye listesi tam değil (" + detail + "): çoğunluk korunamayacağından hiçbir üyeye dokunulmaz", EN: "The etcd member list is not complete (" + detail + "): no member is touched because the majority could not be kept"}
	case "etcd_unhealthy":
		return Text{TR: "etcd üyesi " + detail + " sağlıklı değil: önce onarın; bir üyeyi daha durdurmak çoğunluğu kaybettirebilir", EN: "etcd member " + detail + " is not healthy: repair it first; stopping another member could lose the majority"}
	case "etcd_alarm":
		return Text{TR: "etcd alarmı etkin (" + detail + "): önce giderin (alan, bozulma)", EN: "An etcd alarm is active (" + detail + "): clear it first (space, corruption)"}
	case "etcd_api":
		return Text{TR: "etcd durumu okunamadı: " + detail, EN: "The etcd state could not be read: " + detail}
	case "container_behind":
		// detail: "<node>|<compose service>|<image the container runs>": the definition says the service is current (or ahead) but the container still runs an older version
		parts := strings.SplitN(detail, "|", 3)
		for len(parts) < 3 {
			parts = append(parts, "")
		}
		return Text{TR: parts[0] + ": " + parts[1] + " konteyneri hâlâ " + parts[2] + " çalıştırıyor, ama küme tanımı bu servisi güncel gösteriyor (tanım gerçek durumun önünde). Bu adım o düğümü kendiliğinden düzeltmez: veri üzerinde yeni sürümü yedeksiz başlatmak geri dönüşü olmayan bir adımdır. Tanımdaki imaj satırını çalışan sürüme geri alıp adımı yeniden çalıştırın ya da destekle görüşün",
			EN: parts[0] + ": the " + parts[1] + " container still runs " + parts[2] + ", but the cluster definition shows this service as current (the definition is ahead of what runs). This step does not fix that node by itself: starting the new version over the existing data without a way back is irreversible. Put the image line of the definition back to the running version and run the step again, or contact support"}
	case "other_diff":
		node, diff, _ := strings.Cut(detail, "|")
		return Text{TR: node + ": düğüm dosyalarında bu servis dışında bekleyen değişiklik var (" + diff + "); önce Platform → Sistem ve Küme → Küme → \"Düğüm dosyalarını yeniden üret\" ile uygulayın (bir yamadan sonra gerekir; iş bitince yaklaşık bir dakika bekleyip yeniden inceleyin), çünkü bu adım yalnız kendi servisini değiştirir", EN: node + ": the node files have other pending changes (" + diff + "); apply them first with Platform → System and cluster → Cluster → \"Re-render node files\" (needed after a patch; when it has finished wait about a minute and review again), because this step changes only its own service"}
	}
	return Text{TR: string(id) + ": " + code + " " + detail, EN: string(id) + ": " + code + " " + detail}
}

// ClusterBackupAdvice is the "take a backup first" notice of the cluster preview.
var ClusterBackupAdvice = Text{
	TR: "Güncellemeden önce yedek alın (Ayarlar > Yedekleme: \"Şimdi yedekle\") ve her düğümün ClickHouse veri birimini güvenli bir yerde ikinci kopya olarak tutun; geri alınamayan adımlar, yeni sürüm veriyi açtıktan sonra geri dönüş bırakmaz.",
	EN: "Take a backup before the update (Settings > Backup: \"Back up now\") and keep a second copy of each node's ClickHouse data volume somewhere safe; the irreversible steps leave no way back once the new version has opened the data.",
}

// CarryText is what the "carry" step of the Vector update shows (single server and every node of a cluster): the events the old Vector left in the disk buffer and what the new one found.
func CarryText(res vectorup.NodeResult) Text {
	switch {
	case res.BufferBefore >= 0 && res.BufferFound >= 0 && res.BufferChecked:
		return Text{
			TR: fmt.Sprintf("Eski Vector disk tamponunda %d olay bıraktı; yeni Vector %d olay buldu.", res.BufferBefore, res.BufferFound),
			EN: fmt.Sprintf("The old Vector left %d events in the disk buffer; the new Vector found %d.", res.BufferBefore, res.BufferFound)}
	case res.BufferBefore >= 0 && res.BufferChecked:
		return Text{
			TR: fmt.Sprintf("Eski Vector disk tamponunda %d olay bıraktı; kayıt numaraları kaldığı yerden devam ediyor (yeni Vector aynı tamponla çalışıyor).", res.BufferBefore),
			EN: fmt.Sprintf("The old Vector left %d events in the disk buffer; the record numbers continue (the new Vector works on the same buffer).", res.BufferBefore)}
	}
	return Text{
		TR: "Disk tamponunun konumu okunamadı; devir denetlenemedi (Vector tamponu kendisi okur; bu denetim yapılmadı).",
		EN: "The position of the disk buffer could not be read, so the hand-over was not checked (Vector reads the buffer itself; this check was not made)."}
}

// busyKindNames: the exclusive jobs that block an update, in Turkish and English.
var busyKindNames = map[string][2]string{
	"backup":       {"yedekleme turu", "backup round"},
	"backup-now":   {"şimdi yedekle işi", "back-up-now job"},
	"cold-tier":    {"soğuk katman turu", "cold-tier round"},
	"offsite-logs": {"SFTP log kopyası", "off-site log copy"},
	"lifecycle":    {"yaşam döngüsü turu", "lifecycle round"},
	"ch-heal":      {"ClickHouse onarımı", "ClickHouse repair"},
}

// busyJobsText renders the running jobs of a "busy" block: kind and start ("" when the detail names nothing).
func busyJobsText(detail string) (tr, en string) {
	var trs, ens []string
	for _, p := range strings.Split(detail, ";") {
		f := strings.Split(p, "|")
		if f[0] == "" {
			continue
		}
		name := [2]string{f[0], f[0]}
		if n, ok := busyKindNames[f[0]]; ok {
			name = n
		}
		t, e := name[0], name[1]
		if len(f) > 1 {
			if sec, err := strconv.ParseInt(f[1], 10, 64); err == nil && sec > 0 {
				at := time.Unix(sec, 0).UTC().Format("2006-01-02 15:04:05") + " UTC"
				t, e = t+" ("+at+" başladı)", e+" (started "+at+")"
			}
		}
		if len(f) > 2 && f[2] != "" {
			t, e = t+", "+f[2]+" üzerinde", e+", on "+f[2]
		}
		trs, ens = append(trs, t), append(ens, e)
	}
	return strings.Join(trs, ", "), strings.Join(ens, ", ")
}
