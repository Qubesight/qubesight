// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// The suite: every infrastructure service of the installation on one screen, in one safe order (docs/plans/INFRA_UPGRADE_MECHANISM.md, "Update
// everything"). This file is pure: the catalogue (what each service is, what a step costs, what must come before it), the ordering, the overview
// that the screen and the standing notice are built from, and the confirmations. The facts come from the probes of the two executors (the update
// service for a single server, the cluster job for a cluster); the run itself is a loop over the order calling each service's driver.

// ServiceID names an infrastructure service.
type ServiceID string

// The services of the suite.
const (
	SvcKeepalived ServiceID = "keepalived"
	SvcKeeper     ServiceID = "keeper"
	SvcVector     ServiceID = "vector"
	SvcRedpanda   ServiceID = "redpanda"
	SvcClickHouse ServiceID = "clickhouse"
	SvcAssistant  ServiceID = "assistant"
	SvcPatroni    ServiceID = "patroni"
	SvcEtcd       ServiceID = "etcd"
	SvcMinIO      ServiceID = "minio"
	SvcPostgres   ServiceID = "postgres" // single server: the metadata PostgreSQL (a cluster's PostgreSQL is Patroni)
	SvcHelpers    ServiceID = "helpers"  // single server: the data-init helper and the Guardium-restore helper database (stateless); cluster: the restore helper of each node
	// SvcGateway is a product image (the front door); the suite only shows it (AutoManual): it moves with the signed patch, see gateway.go.
	SvcGateway ServiceID = "gateway"
)

// Automation says what the product does for a service in this build.
type Automation string

const (
	// AutoYes: the screen runs it.
	AutoYes Automation = "auto"
	// AutoManual: the service can be behind, the screen shows it and says why it is not moved automatically in this build.
	AutoManual Automation = "manual"
	// AutoPending: the target is not part of this build yet; the entry is a placeholder and never counts as behind.
	AutoPending Automation = "pending"
)

// Reversal says how far a step can be taken back.
type Reversal string

const (
	// ReversalYes: a failed step puts the old definition back; the old version is intact until the step is done.
	ReversalYes Reversal = "yes"
	// ReversalUntilOpen: reversible until a point the plan names (Redpanda: until intake is reopened on the new brokers; ClickHouse: until the new
	// version has opened the data directory).
	ReversalUntilOpen Reversal = "until_open"
	// ReversalNo: there is no way back once the step is done (a backup first).
	ReversalNo Reversal = "no"
)

// Cost is what a step costs the administrator.
type Cost struct {
	Down       Text     // what is unavailable while it runs
	Duration   Text     // how long (measured or estimated; the lab plan records the measurement)
	Reversible Reversal // how far it can be taken back
	Reverse    Text     // the sentence that explains the reversal
	// Confirm: the confirmations the administrator gives for this step, by mode ("single" / "cluster"). A service that needs none has an empty list.
	Confirm map[string][]string
}

// Def is one catalogue entry.
type Def struct {
	ID      ServiceID
	Title   Text
	Summary Text
	Auto    Automation
	Single  bool        // the service exists on a single server (Community or Enterprise)
	Cluster bool        // the service exists on a cluster
	After   []ServiceID // must run after these when both are behind
	Why     Text        // why the service stands where it stands
	Cost    Cost
	Manual  Text // AutoManual: why it is not automated and what to do instead
}

// Catalog is the suite in its default order (the order a run takes when everything is behind). Order() derives the run order from After, so a service
// that is not behind or not present simply leaves a gap; TestCatalogOrderIsTopological keeps the two in agreement.
var Catalog = []Def{
	{ID: SvcGateway, Single: true, Cluster: true, Auto: AutoManual,
		Title:   Text{TR: "Ön kapı (gateway)", EN: "Front door (gateway)"},
		Summary: Text{TR: "Arayüz ve API'nin önündeki ağ geçidi. Ürünün kendi imajıdır: imzalı yama taşır. 2.0.141 ile gelen /_qs/ready ucunu sanal IP sağlık denetimi sorar; eski ön kapı bu soruya yanıt veremez ve denetim o düğümde eski port denetimine döner.", EN: "The gateway in front of the UI and the API. It is a product image carried by the signed patch. The 2.0.141 endpoint /_qs/ready is what the virtual-IP health check asks; an older gateway cannot answer it and the check falls back to the plain port check on that node."},
		Manual:  Text{TR: "Bu bileşen altyapı imajı değil ürün imajıdır; bu ekrandan değil imzalı yamayla yenilenir. Ayarlar > Yama Yönetimi'nden en son imzalı yamayı uygulayın (yama ön kapı imajını taşır; kümede kaynak düğümden sonra diğer düğümlere otomatik düğüm güncellemesi iner). Yama uygulanmış ve bu satır sürüyorsa son yama çalıştırmasının günlüğüne bakın: yeni ön kapı sağlıklı açılmadıysa eski imaj geri konmuştur.", EN: "This is a product image, not an infrastructure image: it is renewed by the signed patch, not from this screen. Apply the latest signed patch in Settings > Patch Management (the patch carries the gateway image; on a cluster the automatic node update brings it to the other nodes after the source node). If the patch was applied and this row stays, read the log of the last patch run: when the new gateway did not come up healthy the old image was put back."}},
	{ID: SvcKeepalived, Cluster: true, Auto: AutoYes,
		Title:   Text{TR: "keepalived sanal IP sağlık denetimi", EN: "keepalived virtual-IP health check"},
		Summary: Text{TR: "Sanal IP'yi uygulamanın gerçek durumuna bağlayan denetim (eski sürümde süreç ayakta olsa da uygulama kapalıyken adres yerinde kalır).", EN: "The check that ties the virtual IP to the real state of the application (the old one keeps the address on a node whose application is down while the process is up)."},
		Why:     Text{TR: "İlk sırada: sanal IP sonraki adımlarda (Vector değişirken, Redpanda değişirken) uygulamanın durumunu izlesin; adımın kendisi kesinti yaratmaz.", EN: "First: from here on the virtual IP follows the application during the next steps (Vector swap, Redpanda replacement); the step itself causes no outage."},
		Cost: Cost{Down: Text{TR: "Kesinti yok; adresi tutan düğümde adres birkaç saniye eşe geçer (ölçülüp bildirilir).", EN: "No outage; on the node that holds the address the address moves to its peer for a few seconds (measured and reported)."},
			Duration: Text{TR: "düğüm başına yaklaşık 1 dakika", EN: "about 1 minute per node"}, Reversible: ReversalYes,
			Reverse: Text{TR: "Başarısız adımda eski imaj ve tanım geri konur; iş yeniden başlatılabilir.", EN: "A failed step puts the old image and definition back; the job can be started again."},
			Confirm: map[string][]string{"cluster": {}}}},
	{ID: SvcKeeper, Cluster: true, Auto: AutoYes,
		Title:   Text{TR: "ClickHouse Keeper", EN: "ClickHouse Keeper"},
		Summary: Text{TR: "Çoğaltmanın oy birliği hizmeti; ayrı Keeper imajı ve raft portunda karşılıklı TLS.", EN: "The consensus service of replication; its own Keeper image and mutual TLS on the raft port."},
		Why:     Text{TR: "ClickHouse'tan önce: ClickHouse adımının sağlık kapısı sağlıklı bir Keeper çoğunluğu ister; Keeper üyeleri tek tek, çoğunluk korunarak değişir.", EN: "Before ClickHouse: the ClickHouse health gate needs a healthy Keeper quorum; the members are replaced one at a time with the quorum kept."},
		Cost: Cost{Down: Text{TR: "Kesinti yok (çoğunluk her adımda korunur).", EN: "No outage (the quorum is kept at every step)."},
			Duration: Text{TR: "üye başına birkaç dakika", EN: "a few minutes per member"}, Reversible: ReversalYes,
			Reverse: Text{TR: "Başarısız üye eski tanımına döner; hedefe ulaşmış üyelere dokunulmaz; iş yeniden çalıştırılabilir.", EN: "A failing member returns to its old definition; members already on the target are not touched; the job can be run again."},
			Confirm: map[string][]string{"cluster": {}}}},
	{ID: SvcEtcd, Cluster: true, Auto: AutoYes, After: []ServiceID{SvcKeepalived},
		Title:   Text{TR: "etcd (Patroni koordinasyonu)", EN: "etcd (Patroni coordination)"},
		Summary: Text{TR: "3.5.35 → 3.5.37 aynı hat yaması. Üç üye (tanık dahil) tek tek değişir.", EN: "3.5.35 → 3.5.37 same-line patch. The three members (the witness included) are replaced one at a time."},
		Why:     Text{TR: "Erken: veri yoluna girmez ve süresi kısadır; sağlıksız bir grup (alarm, eksik üye) uzun adımlardan önce görünür. Patroni'den önce: Patroni liderlik anahtarını etcd'de tutar; etcd önce yeni sürüme geçer, sonra Patroni'ye dokunulur.", EN: "Early: it is not in the data path and short; an unhealthy group (an alarm, a missing member) shows before the long steps. Before Patroni: Patroni keeps its leader key in etcd; etcd moves first, Patroni after."},
		Cost: Cost{Down: Text{TR: "Kesinti beklenmez: üye yeniden başlarken kalan ikisi çoğunluktur; etcd liderinin yeniden başlaması yaklaşık bir saniyelik seçim yapar (Patroni'nin 20 sn anahtar süresinin çok altında, PostgreSQL lideri değişmez).", EN: "No outage expected: the other two members are the majority while one restarts; restarting the etcd leader causes an election of about a second (far below Patroni's 20 s key TTL; the PostgreSQL leader does not change)."},
			Duration: Text{TR: "üye başına 1-2 dakika (lab ölçümü bekleniyor)", EN: "1-2 minutes per member (lab measurement pending)"}, Reversible: ReversalYes,
			Reverse: Text{TR: "Kapıdan geçmeyen üye eski tanımına ve eski imajına döner; hedefe ulaşmış üyelere dokunulmaz; veri dizini hiç silinmez.", EN: "A member that does not pass the gate returns to its old definition and image; members already on the target are not touched; the data directory is never deleted."},
			Confirm: map[string][]string{"cluster": {}}}},
	{ID: SvcPatroni, Cluster: true, Auto: AutoYes, After: []ServiceID{SvcEtcd},
		Title:   Text{TR: "Patroni (PostgreSQL yüksek erişilebilirlik)", EN: "Patroni (PostgreSQL high availability)"},
		Summary: Text{TR: "4.1.5 → 4.1.6 aynı hat yaması. Önce kopya, sonra kontrollü lider devri, en son eski lider.", EN: "4.1.5 → 4.1.6 same-line patch. The replica first, then a controlled leader switchover, the old leader last."},
		Why:     Text{TR: "etcd'den sonra: Patroni etcd'ye bağlıdır. Erken: üst veri veritabanının (ayarlar, kullanıcılar, alarm ve rapor tanımları) kısa duraklaması uzun adımlardan önce yaşanır; grup sağlıksızsa (lider yok, gecikme, zaman çizgisi farkı) adım hiçbir şeye dokunmadan reddeder.", EN: "After etcd: Patroni depends on it. Early: the short pause of the metadata database (settings, users, alert and report definitions) happens before the long steps; if the group is unhealthy (no leader, lag, timeline mismatch) the step refuses without touching anything."},
		Cost: Cost{Down: Text{TR: "Üst veri veritabanı (PostgreSQL) lider devri sırasında birkaç saniye yazmaz: ayarlar/kullanıcı/rapor tanımı değişiklikleri bu sürede başarısız olur ve uygulamalar yeni lidere yeniden bağlanır; kopya yeniden başlarken senkron yazım Patroni kopyayı senkrondan çıkarana dek bir an bekleyebilir. Log alımı ve ClickHouse etkilenmez.", EN: "The metadata database (PostgreSQL) does not accept writes for a few seconds during the leader switchover: changes to settings, users and report definitions fail in that window and the applications reconnect to the new leader; while a replica restarts, a synchronous commit can wait a moment until Patroni takes the replica out of synchronous replication. Log ingest and ClickHouse are not affected."},
			Duration: Text{TR: "düğüm başına 2-4 dakika, lider devri birkaç saniye (lab ölçümü bekleniyor)", EN: "2-4 minutes per node, the switchover a few seconds (lab measurement pending)"}, Reversible: ReversalYes,
			Reverse: Text{TR: "Kapıdan geçmeyen düğüm eski tanımına ve imajına döner; lider devri geri alınmaz (yeni lider sağlıklı bir kopyadır) ama veri kaybı olmaz; hedefe ulaşmış düğümlere dokunulmaz.", EN: "A node that does not pass the gate returns to its old definition and image; the switchover is not undone (the new leader is a healthy replica) but loses no data; nodes already on the target are not touched."},
			Confirm: map[string][]string{"cluster": {}}}},
	{ID: SvcPostgres, Single: true, Cluster: false, Auto: AutoYes,
		Title:   Text{TR: "PostgreSQL (üst veri veritabanı)", EN: "PostgreSQL (metadata database)"},
		Summary: Text{TR: "Ayarlar, kullanıcılar, alarm ve rapor tanımlarının veritabanı. Aynı ana sürüm (16), yalnız küçük sürüm yenilemesi: işletim sistemi paketleri güncel, güvenlik bulgusu veren gosu yardımcısı değiştirildi. Veri biçimi değişmez.", EN: "The database of settings, users, alert and report definitions. Same major version (16), minor refresh only: the operating-system packages are current and the gosu helper that carried security findings is replaced. The data format does not change."},
		Why:     Text{TR: "Tek sunucuda ilk sırada: ürünün kendi veritabanıdır; sağlık kapısı (aynı sistem kimliği, aynı zaman çizgisi, uygulamanın yeniden bağlanması) ilk bu adımda görülür ve uzun adımlardan önce başarısızlık en ucuza mal olur. Log hattına dokunmaz.", EN: "First on a single server: it is the product's own database; its health gate (same system identifier, same timeline, the application reconnects) is seen at the cheapest point, before the long steps. It does not touch the log pipeline."},
		Cost: Cost{Down: Text{TR: "Üst veri veritabanı yaklaşık 10-30 saniye yanıt vermez: arayüz ve API bu sürede hata verebilir, giriş yapılamaz, ayar yazılamaz. Log alımı ve ClickHouse etkilenmez; olaylar kuyrukta bekler.", EN: "The metadata database does not answer for about 10-30 seconds: the UI and the API can return errors in that time, no one can sign in, no setting can be written. Log intake and ClickHouse are not affected; events wait in the queue."},
			Duration: Text{TR: "yaklaşık 10-30 saniye (ölçüm raporlanır)", EN: "about 10-30 seconds (the measurement is reported)"}, Reversible: ReversalYes,
			Reverse: Text{TR: "Sağlık kapısı geçmezse eski imaj geri konur ve aynı veri dizini yeniden açılır (aynı küçük sürüm; veri dizini değişmez).", EN: "If the health gate does not pass, the old image is put back and the same data directory is opened again (same minor version; the data directory does not change)."},
			Confirm: map[string][]string{"single": {}}}},
	{ID: SvcVector, Single: true, Cluster: true, Auto: AutoYes, After: []ServiceID{SvcKeepalived},
		Title:   Text{TR: "Vector (log alım hattı)", EN: "Vector (log intake pipeline)"},
		Summary: Text{TR: "Syslog/Filebeat girişini alıp Kafka'ya yazan hat; 0.38 sürümünde yayımlanmış üç güvenlik açığı vardır.", EN: "The pipeline that takes syslog/Filebeat input and writes it to Kafka; 0.38 carries three published advisories."},
		Why:     Text{TR: "Redpanda'dan önce: hat sağlıkken değişir (disk tamponu boştur, drenaj kuralı kolayca sağlanır); Redpanda adımı sonra zaten yeni Vector'ü durdurup başlatır. keepalived'den sonra: sanal IP uygulamayı izlerken adres sahibi düğüm sona bırakılır.", EN: "Before Redpanda: it is swapped while the pipeline is healthy (the disk buffer is empty, the drain rule is met at once); the Redpanda step then stops and starts the already-new Vector. After keepalived: the virtual IP follows the application while the holder node is left for last."},
		Cost: Cost{Down: Text{TR: "Düğümde log girişi birkaç saniye dinlemez (eski Vector son ana dek dinler). Durdurma anında disk tamponunda ölçülen girişin en çok yaklaşık 2 saniyesi (en fazla 200.000 olay) bulunur; yeni Vector aynı tamponu okur (tampon biçimi 0.38 ve 0.64 kaynaklarında aynıdır, canlıda çalıştırılarak henüz kanıtlanmadı; okuyamazsa bu olaylar kaybolur, syslog göndericileri yeniden göndermez). Filebeat → Kafka yolu Vector'den geçmez, etkilenmez. Tek sunucuda kısa bir boşluk vardır.", EN: "Log intake on the node does not listen for a few seconds (the old Vector listens until the swap). When it stops, the disk buffer holds at most about 2 seconds of the measured intake (never more than 200,000 events); the new Vector reads the same buffer (the buffer format is the same in the 0.38 and 0.64 sources; not yet proven by a run; if it could not read it, those events would be lost and syslog senders do not resend). The Filebeat → Kafka path does not pass Vector and is not affected. A single server has a short gap."},
			Duration: Text{TR: "düğüm başına 1–3 dakika (lab ölçümü bekleniyor)", EN: "1-3 minutes per node (lab measurement pending)"}, Reversible: ReversalYes,
			Reverse: Text{TR: "Yeni Vector sağlıklı gelmezse eski tanım geri konur ve eski Vector başlatılır; disk tamponu hiç silinmez.", EN: "If the new Vector does not come up healthy the old definition is put back and the old Vector started; the disk buffer is never deleted."},
			Confirm: map[string][]string{"single": {"gap"}, "cluster": {}}}},
	{ID: SvcRedpanda, Single: true, Cluster: true, Auto: AutoYes, After: []ServiceID{SvcVector},
		Title:   Text{TR: "Redpanda (Kafka aracısı)", EN: "Redpanda (Kafka broker)"},
		Summary: Text{TR: "Hattın ara tamponu; 23.2 sürümü destek dışıdır. Tüm aracılar (tanık dahil) birlikte değiştirilir.", EN: "The pipeline's transit buffer; 23.2 is out of support. All brokers (the witness included) are replaced together."},
		Why:     Text{TR: "Vector'den sonra: Vector'ün disk tamponu, aracı değişirken olayları korur. ClickHouse'tan önce: kenar kesintisi dakikalarla sınırlıdır ve ClickHouse'un uzun süresine eklenmez (bkz. “neden iki ayrı pencere”).", EN: "After Vector: its disk buffer protects events while the broker is replaced. Before ClickHouse: the edge outage stays minutes long and is not added to the long ClickHouse window (see \"why two windows\")."},
		Cost: Cost{Down: Text{TR: "Kenarda log kabulü ve işleme dakikalarca durur; olaylar Vector disk tamponunda ve Filebeat'te bekler. Sanal IP'li kümede sanal IP bu sürede her iki düğümden kalkar (arayüze sanal IP ile ulaşılamaz, düğüm adresleri açık kalır) ve göndericiler bağlantı hatasıyla yeniden dener; sanal IP olmayan kurulumda kapıyı işin kendisi kapatır (aracının dışa açık Kafka portu 127.0.0.1'e alınır, eski araç bir kez birkaç saniye yeniden başlatılır; Filebeat'i elle durdurmanız gerekmez), sunucunun kendisinde yazan bir gönderici kalırsa iş hiçbir şeyi kaybetmeden durur. Düz TCP syslog'un onayı yoktur: bağlantının koptuğu anda yoldaki satırlar kaybolabilir (UDP syslog dinleyicisi yoktur). API, ClickHouse ve PostgreSQL etkilenmez.", EN: "Log acceptance at the edge and processing stop for minutes; events wait in Vector's disk buffer and at Filebeat. On a cluster with a virtual IP the address leaves both nodes meanwhile (the GUI is not reachable through it, the node addresses stay up) and the senders retry on a connection error; without a virtual IP the job closes the door itself (the broker's outside Kafka port is republished on 127.0.0.1, the old broker is restarted once for a few seconds; you do not stop Filebeat by hand), and if a sender on the server itself keeps writing the job stops with nothing lost. Plain TCP syslog has no acknowledgement: lines in flight when the connection is cut can be lost (there is no UDP syslog listener). The API, ClickHouse and PostgreSQL are not affected."},
			Duration: Text{TR: "tek sunucuda ~1,5–3 dk, kümede ~3–5 dk (tahmin; lab ölçümü bekleniyor)", EN: "~1.5-3 min on a single server, ~3-5 min on a cluster (estimate; lab measurement pending)"}, Reversible: ReversalUntilOpen,
			Reverse: Text{TR: "Giriş yeni aracılarda yeniden açılana dek geri alınabilir: eski veri dizini adını geri alır ve eski aracılar başlar. Sonrasında geri dönüş yoktur (olaylar yeni kümede).", EN: "Reversible until intake is reopened on the new brokers: the old data directory gets its name back and the old brokers start. Afterwards there is no way back (events exist on the new cluster)."},
			Confirm: map[string][]string{"single": {"downtime"}, "cluster": {"downtime"}}}},
	{ID: SvcMinIO, Single: true, Cluster: true, Auto: AutoYes, After: []ServiceID{SvcRedpanda},
		Title:   Text{TR: "MinIO (değiştirilemez arşiv deposu)", EN: "MinIO (immutable archive store)"},
		Summary: Text{TR: "Kilitli arşivin deposu; QubeSight'ın yamalı yapısı (qs4: kilit atlatmaları ve güvenlik açıkları kapatıldı, web konsolu kapalı). Tek sunucuda yerel MinIO, kümede tanıktaki arşiv ya da ayrı kasa sunucusu.", EN: "The store of the locked archive; QubeSight's patched build (qs4: the lock bypasses and the security advisories are closed, the web Console is off). The local MinIO of a single server, on a cluster the archive on the witness or a separate vault server."},
		Why:     Text{TR: "ClickHouse'tan önce: ClickHouse adımının öncesindeki yedek zaten yamalı depoya yazılır; Redpanda'dan sonra: log hattı bu adımda durmaz, yalnız soğuk katman turu bekletilir.", EN: "Before ClickHouse: the backup taken before the ClickHouse step already goes to the patched store. After Redpanda: the log pipeline is not stopped by this step, only the cold-tier round is held."},
		Cost: Cost{Down: Text{TR: "Arşiv deposu kısa süre (1-3 dk) yanıt vermez; soğuk katman turu bekletilir ve arşiv yazımı bu sürede yapılmaz. ClickHouse depoya kendi S3 diskiyle de yazıyorsa o sürede soğuk veri okumaları ve taşımalar hata verip yeniden denenir (yeni olaylar sıcak diske yazılır). Log alımı, arayüz ve PostgreSQL etkilenmez.", EN: "The archive store does not answer for a short time (1-3 min); the cold-tier round is held and no archive write happens meanwhile. If ClickHouse also uses the store as an S3 disk, reads of cold data and moves fail and are retried in that window (new events go to the hot disk). Log intake, the GUI and PostgreSQL are not affected."},
			Duration: Text{TR: "1-3 dk + envanter süresi (sürüm sayısına bağlı; lab ölçümü bekleniyor)", EN: "1-3 min + the inventory time (depends on the number of versions; lab measurement pending)"}, Reversible: ReversalUntilOpen,
			Reverse: Text{TR: "Kapı (kilit ayarı, her sürümün kimliği/kilidi/yasal tutması, örnek içerik) geçmezse eski imaj ve .minio.sys kopyası otomatik geri konur. Kapı geçip ürün yeni sürüme yazdıktan sonra eski sürüme birebir dönüş yoktur.", EN: "If the gate (lock configuration, the id/lock/legal hold of every version, sample contents) does not pass, the old image and the .minio.sys copy are put back automatically. After the gate passed and the product wrote to the new version there is no exact way back to the old one."},
			Confirm: map[string][]string{"single": {}, "cluster": {}}}},
	{ID: SvcClickHouse, Single: true, Cluster: true, Auto: AutoYes, After: []ServiceID{SvcRedpanda, SvcKeeper, SvcMinIO},
		Title:   Text{TR: "ClickHouse (log veritabanı)", EN: "ClickHouse (log database)"},
		Summary: Text{TR: "Log veritabanı; 24.3 hattı destek dışıdır. Hedef 26.8 LTS.", EN: "The log database; the 24.3 line is out of support. Target: 26.8 LTS."},
		Why:     Text{TR: "En sona yakın: en uzun ve geri alınamaz adım; kendinden önceki her şey doğrulanmış olur. Redpanda'dan sonra: kenar kesintisi ClickHouse süresine eklenmez; ClickHouse dururken log alımı beklemeye alınır (olaylar Kafka'da birikir).", EN: "Near the end: the longest and irreversible step, so everything before it is verified. After Redpanda: the edge outage is not added to the ClickHouse time; while ClickHouse is down ingest is held (events pile up in Kafka)."},
		Cost: Cost{Down: Text{TR: "Log veritabanı ve panolar durur; süre veri hacmine bağlıdır (dakikalar, çok parçalı sistemlerde saatler). Log alımı beklemeye alınır, olaylar kaynakta kalır.", EN: "The log database and the dashboards stop; the time depends on the data volume (minutes, hours with many data parts). Ingest is held; events wait at the source."},
			Duration: Text{TR: "veri hacmine bağlı", EN: "depends on the data volume"}, Reversible: ReversalUntilOpen,
			Reverse: Text{TR: "Yeni sürüm veri dizinini açmadan başarısız olursa eski sürüm geri konur; açtıktan sonra geri dönüş yoktur (önce yedek alın).", EN: "If the new version fails before it opened the data directory the old one is put back; afterwards there is no way back (take a backup first)."},
			Confirm: map[string][]string{"single": {"single_node", "no_rollback"}, "cluster": {"downtime", "no_rollback"}}}},
	{ID: SvcHelpers, Single: true, Cluster: true, Auto: AutoYes, After: []ServiceID{SvcClickHouse},
		Title:   Text{TR: "Yardımcı imajlar (başlangıç ve Guardium geri yükleme)", EN: "Helper images (init and Guardium restore)"},
		Summary: Text{TR: "data-init (alpine) ve Guardium geri yükleme veritabanı: yeni imajlar derlendi/güncellendi (restore-db'de MySQL Shell yok, gosu yeniden derlendi). Durumsuz: compose dosyasındaki imaj satırları değişir.", EN: "data-init (alpine) and the Guardium restore database: new images (restore-db has no MySQL Shell and a rebuilt gosu). Stateless: only the image lines of the compose file change."},
		Why:     Text{TR: "Sonda, ClickHouse'tan sonra: veri yoluna girmez; compose dosyası başka adımlarca (Redpanda, ClickHouse) da okunduğundan en son yazılır.", EN: "Late, after ClickHouse: not on the data path; the compose file is also read by other steps (Redpanda, ClickHouse), so it is written last."},
		Cost: Cost{Down: Text{TR: "Kesinti yok. Geri yükleme veritabanı (varsa) yeniden oluşturulur: bir geri yükleme sürerken adım reddedilir; geri yükleme verisi her geri yüklemede arşivden yeniden kurulur.", EN: "No outage. The restore database (if present) is recreated: while a restore runs the step is refused; its data is rebuilt from the archive on every restore."},
			Duration: Text{TR: "yaklaşık 1 dakika", EN: "about 1 minute"}, Reversible: ReversalYes,
			Reverse: Text{TR: "Eski compose dosyası .qs-prev olarak kalır; başarısız olursa geri konur. Kümede düğüm düğüm ilerler: sağlık kapısından geçmeyen düğümde eski tanım geri konur, sonraki düğümlere geçilmez.", EN: "The old compose file stays as .qs-prev and is put back on failure. On a cluster it goes node by node: a node that does not pass the health gate gets its old definition back and the later nodes are not touched."},
			Confirm: map[string][]string{"single": {}, "cluster": {}}}},
	{ID: SvcAssistant, Single: true, Cluster: false, Auto: AutoYes,
		Title:   Text{TR: "Yapay zekâ yardımcısı başlatma betiği", EN: "AI assistant start script"},
		Summary: Text{TR: "Yardımcı servisinin başlatma tanımı (sarmalayıcı sürümü 3); eski kurulumlarda eski tanım kalır.", EN: "The start definition of the assistant service (wrapper version 3); older installs keep the old definition."},
		Why:     Text{TR: "Veri yoluna dokunmaz; sonda, diğerlerinin sonucunu etkilemez.", EN: "It does not touch the data path; last, so it never affects the result of the others."},
		Cost: Cost{Down: Text{TR: "Yalnız yardımcı servisi bir dakika kullanılamaz; veri riski yoktur.", EN: "Only the assistant service is unavailable for about a minute; no data risk."},
			Duration: Text{TR: "yaklaşık 1 dakika", EN: "about 1 minute"}, Reversible: ReversalYes,
			Reverse: Text{TR: "Eski tanım .qs-prev olarak kalır; başarısız olursa geri konur.", EN: "The old definition stays as .qs-prev and is put back on failure."},
			Confirm: map[string][]string{"single": {}}}},
}

// RecordOnlyCost is what a step costs that only records an observed generation (State.RecordOnly): the node already runs the current definition, nothing is
// restarted, nothing is unavailable and nothing can need a way back.
var RecordOnlyCost = Cost{
	Down:       Text{TR: "Hiçbir şey yeniden başlatılmaz ve hiçbir şey kesintiye uğramaz: adım yalnızca düğümün bu servisin güncel tanımını zaten çalıştırdığını küme tanımına kaydeder (düğümde gözlenen durum: çalışan imaj ve düğümdeki tanım hedefle aynı).", EN: "Nothing is restarted and nothing is interrupted: the step only records in the cluster definition that the node already runs the current definition of this service (observed on the node: the running image and the definition on the node equal the target)."},
	Duration:   Text{TR: "birkaç saniye", EN: "a few seconds"},
	Reversible: ReversalYes,
	Reverse:    Text{TR: "Geri alınacak bir şey yoktur: düğüme dokunulmaz, yalnızca kayıt güncellenir.", EN: "There is nothing to take back: no node is touched, only the record is updated."},
}

// DefOf returns the catalogue entry of a service.
func DefOf(id ServiceID) (Def, bool) {
	for _, d := range Catalog {
		if d.ID == id {
			return d, true
		}
	}
	return Def{}, false
}

// Order returns the run order for the services that are behind (and runnable) on an installation: the catalogue order restricted to them, with each
// service after the services it must follow (After) that are also in the set. The catalogue is already topological, so this is the catalogue order; the
// function still enforces After so a catalogue edit that breaks it is caught (TestCatalogOrderIsTopological) and an explicit subset cannot run in a
// wrong order.
func Order(set []ServiceID) []ServiceID {
	in := map[ServiceID]bool{}
	for _, s := range set {
		in[s] = true
	}
	var out []ServiceID
	done := map[ServiceID]bool{}
	var visit func(id ServiceID)
	visit = func(id ServiceID) {
		if done[id] || !in[id] {
			return
		}
		done[id] = true
		if d, ok := DefOf(id); ok {
			for _, a := range d.After {
				visit(a)
			}
		}
		out = append(out, id)
	}
	for _, d := range Catalog {
		visit(d.ID)
	}
	return out
}

// BlockView is a refusal as the screen shows it.
type BlockView struct {
	Node   string `json:"node,omitempty"`
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
	TR     string `json:"reason"`
	EN     string `json:"reason_en"`
}

// NodeView is one node of a service (cluster).
type NodeView struct {
	Name    string `json:"name"`
	Running string `json:"running,omitempty"`
	Behind  bool   `json:"behind"`
	State   string `json:"state,omitempty"` // current | update | blocked | unreachable
}

// State is what a probe learned about one service on this installation.
type State struct {
	ID      ServiceID
	Present bool   // the service exists here (a server without the minio profile: false)
	Known   bool   // the running version or generation could be read
	Running string // what runs ("0.38.0", "23.2.29", "wrapper 1")
	Target  string // what this release ships
	Behind  bool
	// Unfinished: the service is on the target but the run that moved it ended failed or unfinished AFTER the point of no return (Redpanda: the flow check failed after
	// intake was reopened; ClickHouse: the health gate failed on the new version). The row is runnable: a new start runs only the remaining checks and cleanup.
	Unfinished bool
	Image      string // present | tar | pull | copy | channel | build | missing (how the target image reaches the node; empty = no image involved)
	// ImageRef: with Image "channel", the reference of the image the control plane must fetch from the update channel before the step starts.
	ImageRef string
	Blocks   []BlockView
	Nodes    []NodeView
	Notes    []Text
	// NotNeeded: confirmation codes of the catalogue entry that this probe found unnecessary (for example "no_rollback" for an image-only ClickHouse refresh).
	NotNeeded []string
	// RecordOnly: every node that is behind by its recorded generation already runs the current one (observed on the node); the step only writes that into the cluster
	// definition and restarts nothing. The row needs none of the confirmations of the service and says so (RecordOnlyCost).
	RecordOnly bool
	// Alert: a job of this service left log intake CLOSED (the outside Kafka port published on the local address only, or Vector stopped). It is shown on the row and in
	// the standing notice, whatever else the row says, because senders meet a refused connection for as long as it stands.
	Alert *Text
}

// Row is one line of the screen: the catalogue entry, the probe and the position in the run.
type Row struct {
	ID         ServiceID   `json:"id"`
	Title      Text        `json:"-"`
	TitleTR    string      `json:"title"`
	TitleEN    string      `json:"title_en"`
	SummaryTR  string      `json:"summary"`
	SummaryEN  string      `json:"summary_en"`
	Auto       Automation  `json:"auto"`
	Present    bool        `json:"present"`
	Known      bool        `json:"known"`
	Running    string      `json:"running,omitempty"`
	Target     string      `json:"target,omitempty"`
	Behind     bool        `json:"behind"`
	Unfinished bool        `json:"unfinished,omitempty"`  // on the target, but the last run did not pass its final check
	RecordOnly bool        `json:"record_only,omitempty"` // the step only records an observed state and restarts nothing (State.RecordOnly)
	Runnable   bool        `json:"runnable"`              // behind (or unfinished), automated, no refusal
	Position   int         `json:"position,omitempty"`
	WhyTR      string      `json:"why,omitempty"`
	WhyEN      string      `json:"why_en,omitempty"`
	DownTR     string      `json:"down,omitempty"`
	DownEN     string      `json:"down_en,omitempty"`
	DurationTR string      `json:"duration,omitempty"`
	DurationEN string      `json:"duration_en,omitempty"`
	Reversible Reversal    `json:"reversible,omitempty"`
	ReverseTR  string      `json:"reverse,omitempty"`
	ReverseEN  string      `json:"reverse_en,omitempty"`
	ManualTR   string      `json:"manual,omitempty"`
	ManualEN   string      `json:"manual_en,omitempty"`
	Confirm    []string    `json:"confirm,omitempty"` // required confirmations of this service, "<service>:<code>"
	Image      string      `json:"image,omitempty"`
	ImageRef   string      `json:"image_ref,omitempty"` // with image "channel": the image the control plane downloads from the update channel when the update starts
	Blocks     []BlockView `json:"blocks,omitempty"`
	Nodes      []NodeView  `json:"nodes,omitempty"`
	Notes      []NoteView  `json:"notes,omitempty"`
	AlertTR    string      `json:"alert,omitempty"` // log intake is closed by an unfinished job of this service (see State.Alert)
	AlertEN    string      `json:"alert_en,omitempty"`
	State      string      `json:"state"` // current | behind | unfinished | blocked | manual | pending | unknown
}

// NoteView is a fact of a service that is not a refusal.
type NoteView struct {
	TR string `json:"tr"`
	EN string `json:"en"`
}

// Overview is the whole screen: every service of the installation, the run order, and the notice.
type Overview struct {
	Mode    string      `json:"mode"` // single | cluster
	Rows    []Row       `json:"services"`
	Order   []ServiceID `json:"order"`
	Behind  []ServiceID `json:"behind"` // every service that is behind, automated or not
	Notice  Notice      `json:"notice"`
	Confirm []string    `json:"confirm"` // every confirmation the run needs (the union over Order), "<service>:<code>"
	Hash    string      `json:"plan_hash,omitempty"`
}

// ConfirmKey is the wire form of one confirmation.
func ConfirmKey(id ServiceID, code string) string { return string(id) + ":" + code }

// Confirmations returns the confirmations a service needs in the mode, in the wire form.
func Confirmations(id ServiceID, mode string) []string {
	d, ok := DefOf(id)
	if !ok {
		return nil
	}
	var out []string
	for _, c := range d.Cost.Confirm[mode] {
		out = append(out, ConfirmKey(id, c))
	}
	return out
}

// withoutCodes drops the confirmations whose code the probe found unnecessary.
func withoutCodes(keys []string, id ServiceID, skip []string) []string {
	if len(skip) == 0 {
		return keys
	}
	drop := map[string]bool{}
	for _, c := range skip {
		drop[ConfirmKey(id, c)] = true
	}
	out := []string{}
	for _, k := range keys {
		if !drop[k] {
			out = append(out, k)
		}
	}
	return out
}

// BuildOverview assembles the screen from the probes. states: one per probed service (a service without a state is not shown). Only services of the
// mode appear. A service is Runnable when it is behind, automated and has no refusal; the order contains the runnable ones.
func BuildOverview(mode string, states []State) Overview {
	ov := Overview{Mode: mode, Rows: []Row{}, Order: []ServiceID{}, Behind: []ServiceID{}, Confirm: []string{}}
	by := map[ServiceID]State{}
	for _, s := range states {
		by[s.ID] = s
	}
	var runnable []ServiceID
	for _, d := range Catalog {
		if (mode == "cluster" && !d.Cluster) || (mode != "cluster" && !d.Single) {
			continue
		}
		s, probed := by[d.ID]
		if !probed || !s.Present {
			continue
		}
		r := Row{ID: d.ID, Title: d.Title, TitleTR: d.Title.TR, TitleEN: d.Title.EN, SummaryTR: d.Summary.TR, SummaryEN: d.Summary.EN, Auto: d.Auto,
			Present: true, Known: s.Known, Running: s.Running, Target: s.Target, Behind: s.Behind && d.Auto != AutoPending, Unfinished: s.Unfinished && d.Auto == AutoYes, Image: s.Image, ImageRef: s.ImageRef,
			Blocks: s.Blocks, Nodes: s.Nodes, WhyTR: d.Why.TR, WhyEN: d.Why.EN,
			DownTR: d.Cost.Down.TR, DownEN: d.Cost.Down.EN, DurationTR: d.Cost.Duration.TR, DurationEN: d.Cost.Duration.EN,
			Reversible: d.Cost.Reversible, ReverseTR: d.Cost.Reverse.TR, ReverseEN: d.Cost.Reverse.EN, ManualTR: d.Manual.TR, ManualEN: d.Manual.EN}
		if s.RecordOnly {
			// what the step costs is what it does: nothing is restarted, so the cost of the service's real update does not apply
			r.RecordOnly = true
			r.DownTR, r.DownEN = RecordOnlyCost.Down.TR, RecordOnlyCost.Down.EN
			r.DurationTR, r.DurationEN = RecordOnlyCost.Duration.TR, RecordOnlyCost.Duration.EN
			r.Reversible, r.ReverseTR, r.ReverseEN = RecordOnlyCost.Reversible, RecordOnlyCost.Reverse.TR, RecordOnlyCost.Reverse.EN
		}
		for _, n := range s.Notes {
			r.Notes = append(r.Notes, NoteView{TR: n.TR, EN: n.EN})
		}
		if s.Alert != nil {
			r.AlertTR, r.AlertEN = s.Alert.TR, s.Alert.EN
		}
		switch {
		case d.Auto == AutoPending:
			r.State = "pending"
		case !s.Known && !s.Behind && !r.Unfinished:
			r.State = "unknown"
		case !r.Behind && !r.Unfinished:
			r.State = "current"
		case d.Auto == AutoManual:
			r.State = "manual"
		case len(s.Blocks) > 0:
			r.State = "blocked"
		case !r.Behind:
			// on the target, last check not passed: the run does only what is left (checks, cleanup) and closes the record
			r.State = "unfinished"
			r.Runnable = true
		default:
			r.State = "behind"
			r.Runnable = true
		}
		if r.Behind {
			ov.Behind = append(ov.Behind, d.ID)
		}
		if r.Runnable {
			runnable = append(runnable, d.ID)
		}
		ov.Rows = append(ov.Rows, r)
	}
	ov.Order = Order(runnable)
	pos := map[ServiceID]int{}
	for i, id := range ov.Order {
		pos[id] = i + 1
	}
	for i := range ov.Rows {
		ov.Rows[i].Position = pos[ov.Rows[i].ID]
		if ov.Rows[i].Runnable && ov.Rows[i].RecordOnly {
			ov.Rows[i].Confirm = []string{} // a step that only records an observed state restarts nothing: there is nothing to confirm
		} else if ov.Rows[i].Runnable {
			ov.Rows[i].Confirm = withoutCodes(Confirmations(ov.Rows[i].ID, mode), ov.Rows[i].ID, by[ov.Rows[i].ID].NotNeeded)
		}
	}
	for _, id := range ov.Order {
		for _, r := range ov.Rows {
			if r.ID == id {
				ov.Confirm = append(ov.Confirm, r.Confirm...)
			}
		}
	}
	ov.Notice = BehindNotice(ov.Rows)
	ov.Hash = overviewHash(ov)
	return ov
}

func overviewHash(ov Overview) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|", ov.Mode)
	for _, r := range ov.Rows {
		var codes []string
		for _, b := range r.Blocks {
			codes = append(codes, b.Node+":"+b.Code)
		}
		sort.Strings(codes)
		// "channel" (the archive is downloaded when the update starts) and "tar" (the archive is staged) are the same plan: staging it must not change the hash the preview gave
		img := r.Image
		if img == "channel" {
			img = "tar"
		}
		fmt.Fprintf(h, "%s=%s>%s b=%v u=%v r=%v i=%s ro=%v [%s];", r.ID, r.Running, r.Target, r.Behind, r.Unfinished, r.Runnable, img, r.RecordOnly, strings.Join(codes, ","))
	}
	fmt.Fprintf(h, "order=%v", ov.Order)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Notice is the standing notice for administrators (non-dismissable while anything is behind).
type Notice struct {
	Active bool        `json:"active"`
	Names  []ServiceID `json:"names"`
	TR     string      `json:"tr,omitempty"`
	EN     string      `json:"en,omitempty"`
	// Actionable: at least one behind service can be moved from the screen.
	Actionable bool `json:"actionable"`
}

// BehindNotice names what is behind. Pending placeholders never count; a manual service counts (the gap is real) and the text says it is not automated.
func BehindNotice(rows []Row) Notice {
	return withAlerts(rows, withUnfinished(rows, behindNotice(rows)))
}

// withAlerts puts the text of every row that left log intake closed in front of the notice: it is the one thing on the screen that cannot wait.
func withAlerts(rows []Row, n Notice) Notice {
	var trs, ens []string
	for _, r := range rows {
		if r.AlertTR != "" || r.AlertEN != "" {
			trs, ens = append(trs, r.AlertTR), append(ens, r.AlertEN)
			if !slices.Contains(n.Names, r.ID) {
				n.Names = append(n.Names, r.ID)
			}
		}
	}
	if len(trs) == 0 {
		return n
	}
	tr, en := strings.Join(trs, " "), strings.Join(ens, " ")
	if n.Active {
		tr, en = tr+" "+n.TR, en+" "+n.EN
	}
	n.TR, n.EN, n.Active, n.Actionable = tr, en, true, true
	return n
}

func withUnfinished(rows []Row, n Notice) Notice {
	var trs, ens []string
	for _, r := range rows {
		if r.Unfinished && !r.Behind {
			n.Names = append(n.Names, r.ID)
			trs, ens = append(trs, r.TitleTR), append(ens, r.TitleEN)
		}
	}
	if len(trs) == 0 {
		return n
	}
	n.Actionable = true
	tr := strings.Join(trs, "; ") + ": güncelleme yapıldı, son denetim geçmedi; “Altyapıyı güncelle” ekranından denetimi yeniden çalıştırın."
	en := strings.Join(ens, "; ") + ": the update is done but the final check did not pass; run the check again from \"Update infrastructure\"."
	if n.Active {
		n.TR, n.EN = n.TR+" "+tr, n.EN+" "+en
	} else {
		n.TR, n.EN = tr, en
	}
	n.Active = true
	return n
}

func behindNotice(rows []Row) Notice {
	var n Notice
	var trs, ens []string
	for _, r := range rows {
		if !r.Behind {
			continue
		}
		n.Names = append(n.Names, r.ID)
		tr, en := r.TitleTR, r.TitleEN
		if r.Running != "" {
			tr, en = tr+" ("+r.Running+")", en+" ("+r.Running+")"
		}
		if r.Auto == AutoManual {
			tr, en = tr+" – otomatik değil", en+" – not automated"
		} else {
			n.Actionable = true
		}
		trs, ens = append(trs, tr), append(ens, en)
	}
	if len(n.Names) == 0 {
		n.Names = []ServiceID{}
		return n
	}
	n.Active = true
	if !n.Actionable {
		// everything behind is a component the screen only shows (the front door moves with the signed patch)
		n.TR = "Bazı bileşenler bu sürümün gerisinde: " + strings.Join(trs, "; ") + ". Bu ekrandan değil, Ayarlar > Yama Yönetimi'nden en son imzalı yamayla yenilenir; ayrıntı “Altyapıyı güncelle” ekranındaki satırda."
		n.EN = "Some components are behind this release: " + strings.Join(ens, "; ") + ". They are renewed by the latest signed patch in Settings > Patch Management, not from this screen; the row in \"Update infrastructure\" says what to do."
		return n
	}
	n.TR = "Altyapı bileşenleri bu sürümün gerisinde ve güvenlik güncellemelerini almıyor: " + strings.Join(trs, "; ") + ". Ayarlar > Yama Yönetimi (küme: Küme > Erişim) altındaki “Altyapıyı güncelle” ekranından güncelleyin."
	n.EN = "Infrastructure components are behind this release and are not receiving security updates: " + strings.Join(ens, "; ") + ". Update them from \"Update infrastructure\" in Settings > Patch Management (cluster: Cluster > Access)."
	return n
}
