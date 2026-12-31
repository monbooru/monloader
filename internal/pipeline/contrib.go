package pipeline

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/contrib"
	"github.com/monbooru/monloader/internal/ptr"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/send"
)

type ContribSender interface {
	contrib.CurrentReader
	HasPersonalKey() bool
	CaughtUp() bool
	RefreshAccount(ctx context.Context) (*ptr.Account, error)
	RefreshTagFilter(ctx context.Context) (*ptr.TagFilter, error)
	PostUpdate(ctx context.Context, u *ptr.C2SUpdate) error
	Contrib() *ptr.ContribStore
	Status() ptr.Status
}

// Rows per POST, matching the hydrus client's upload cadence; a pair
// counts as one row.
const contribChunkWeight = 100

const contribPostRetries = 3

const errContribDenied = "the account has no permission to send this"

var contribRetryBackoff = 2 * time.Second

type contribChunk struct {
	update *ptr.C2SUpdate
	items  []ptr.ContribItem
}

func (p *Processor) processContrib(ctx context.Context, job, snap *queue.Job) error {
	sender, ok := p.ptr.(ContribSender)
	if !ok || sender.Contrib() == nil {
		job.Fail(send.CodePTRUnavailable, "the ptr backend is not available", time.Now())
		return nil
	}
	store := sender.Contrib()

	var items []ptr.ContribItem
	var err error
	if snap.ContribBacklog {
		items, err = store.ClaimBacklog()
	} else {
		items, err = store.ClaimIDs(snap.ContribIDs)
	}
	if err != nil {
		job.Fail(send.CodePTRUnavailable, "claiming staged items: "+err.Error(), time.Now())
		return nil
	}
	if len(items) == 0 {
		job.SetNote("nothing to send")
		return nil
	}
	failStore := func(msg string) {
		for _, it := range items {
			if err := store.FailItem(it.ID, msg); err != nil {
				logx.Warnf("contrib: marking item %d failed: %v", it.ID, err)
			}
		}
	}
	failAll := func(code, msg string) {
		failStore(msg)
		job.Fail(code, msg, time.Now())
	}

	if !sender.HasPersonalKey() {
		failAll(send.CodePTRAccountRequired, "no personal account key is set")
		return nil
	}
	if !sender.CaughtUp() {
		failAll(send.CodePTRSyncing, "the ptr index is not fully synced yet")
		return nil
	}
	acc, err := sender.RefreshAccount(ctx)
	if err != nil {
		// A cancel reads as canceled, but the claimed rows are still
		// released so none strand in 'sending'.
		if ctx.Err() != nil {
			failStore("job canceled")
			return ctx.Err()
		}
		code := send.CodePTRAccountRequired
		if ptr.IsRetryable(err) {
			code = send.CodePTRUnavailable
		}
		failAll(code, "reading the account: "+err.Error())
		return nil
	}
	if acc.Banned {
		failAll(send.CodePTRBanned, "the account is banned: "+acc.BanReason)
		return nil
	}
	var denied []ptr.ContribItem
	items = slices.DeleteFunc(items, func(it ptr.ContribItem) bool {
		if acc.Type.CanSend(it.Kind) {
			return false
		}
		denied = append(denied, it)
		if err := store.FailItem(it.ID, errContribDenied); err != nil {
			logx.Warnf("contrib: marking item %d failed: %v", it.ID, err)
		}
		return true
	})
	if len(items) == 0 {
		job.Fail(send.CodePTRAccountRequired, errContribDenied, time.Now())
		return nil
	}
	filter, err := sender.RefreshTagFilter(ctx)
	if err != nil {
		if ctx.Err() != nil {
			failStore("job canceled")
			return ctx.Err()
		}
		failAll(send.CodePTRUnavailable, "fetching the tag filter: "+err.Error())
		return nil
	}

	survivors, droppedKnown, droppedFiltered, derr := p.reDiffContrib(sender, store, items, filter, sender.Status().CoveredThrough)
	if derr != nil {
		failAll(send.CodePTRUnavailable, "re-checking against the index: "+derr.Error())
		return nil
	}

	up := p.newContribUpload(job, sender, store, packContribChunks(survivors), denied)
	sent, failedCount, uerr := up.run(ctx)
	if perr := store.PruneLog(); perr != nil {
		logx.Warnf("contrib: pruning the ledger: %v", perr)
	}
	if uerr != nil {
		return uerr
	}
	job.SetNote(contribSummary(sent, droppedKnown, droppedFiltered, failedCount+len(denied)))
	return nil
}

// The server's tag filter drops silently, so it is applied here where the
// drop is counted.
func (p *Processor) reDiffContrib(sender ContribSender, store *ptr.ContribStore, items []ptr.ContribItem, filter *ptr.TagFilter, covered int64) (survivors []ptr.ContribItem, droppedKnown, droppedFiltered int, err error) {
	for _, it := range items {
		resolved, derr := contrib.Resolved(sender, store, it, covered)
		if derr != nil {
			return nil, 0, 0, derr
		}
		if resolved {
			droppedKnown++
			dropContrib(store, it.ID)
			continue
		}
		if it.Kind == loader.ContribMappingAdd {
			if blocked, rule := filter.Blocks(it.Tag); blocked {
				droppedFiltered++
				logx.Infof("contrib: %q dropped by the server tag filter (%s)", it.Tag, rule)
				dropContrib(store, it.ID)
				continue
			}
		}
		survivors = append(survivors, it)
	}
	return survivors, droppedKnown, droppedFiltered, nil
}

// Log only: a failed drop leaves the row claimed until the boot reset re-diffs it.
func dropContrib(store *ptr.ContribStore, id int64) {
	if err := store.Drop(id); err != nil {
		logx.Warnf("contrib: dropping item %d: %v", id, err)
	}
}

type contribUpload struct {
	p      *Processor
	job    *queue.Job
	sender ContribSender
	store  *ptr.ContribStore
	chunks []contribChunk
	// spans[ci] is the [start, end) range of queue items chunk ci owns.
	spans [][2]int
	total int
}

func (p *Processor) newContribUpload(job *queue.Job, sender ContribSender, store *ptr.ContribStore, chunks []contribChunk, denied []ptr.ContribItem) *contribUpload {
	up := &contribUpload{p: p, job: job, sender: sender, store: store, chunks: chunks, spans: make([][2]int, len(chunks))}
	base := p.cfg.Current().MonbooruWebBase()
	var jobItems []queue.Item
	for ci, c := range chunks {
		up.spans[ci][0] = len(jobItems)
		for _, cit := range c.items {
			jobItems = append(jobItems, queue.Item{
				PostID: ptr.ContribQueueLabel(cit.Kind, cit.Tag, cit.Tag2),
				URL:    ptr.ContribItemLink(base, cit.Kind, cit.Tag, cit.Hash),
				Status: send.ItemPending,
			})
		}
		up.spans[ci][1] = len(jobItems)
	}
	up.total = len(jobItems)
	for _, it := range denied {
		jobItems = append(jobItems, queue.Item{
			PostID: ptr.ContribQueueLabel(it.Kind, it.Tag, it.Tag2),
			URL:    ptr.ContribItemLink(base, it.Kind, it.Tag, it.Hash),
			Status: send.ItemFailed, Outcome: send.OutcomeFailed,
			ErrorCode: send.CodePTRAccountRequired, Error: errContribDenied,
		})
	}
	job.SetItems(jobItems)
	return up
}

// An accepted chunk stays committed whatever happens later: the ledger
// must match what the server took.
func (up *contribUpload) run(ctx context.Context) (sent map[string]int, failed int, err error) {
	sleep := time.Duration(up.p.cfg.Current().PTR.CommitSleep * float64(time.Second))
	sent = map[string]int{}
	for i, chunk := range up.chunks {
		if i > 0 && sleep > 0 {
			select {
			case <-time.After(sleep):
			case <-ctx.Done():
				failed += up.failRemainder(i, send.CodeCanceled, "job canceled before sending")
				return sent, failed, ctx.Err()
			}
		}
		if perr := up.p.postContribChunk(ctx, up.sender, chunk); perr != nil {
			if ctx.Err() != nil {
				failed += up.failRemainder(i, send.CodeCanceled, "job canceled before sending")
				return sent, failed, ctx.Err()
			}
			failed += up.failRemainder(i, send.CodePTRUnavailable, perr.Error())
			break
		}
		up.commit(i, chunk, sent)
	}
	return sent, failed, nil
}

func (up *contribUpload) commit(i int, chunk contribChunk, sent map[string]int) {
	for _, it := range chunk.items {
		if _, cerr := up.store.Complete(it); cerr != nil {
			logx.Warnf("contrib: recording item %d in the ledger: %v", it.ID, cerr)
			if ferr := up.store.FailItem(it.ID, "sent, but not recorded in the ledger: "+cerr.Error()); ferr != nil {
				logx.Warnf("contrib: marking item %d failed: %v", it.ID, ferr)
			}
		}
		sent[it.Kind]++
	}
	for k := up.spans[i][0]; k < up.spans[i][1]; k++ {
		up.job.UpdateItem(k, func(it *queue.Item) { it.Status = send.ItemDownloaded })
		up.job.UpdateItem(k, func(it *queue.Item) { it.Status = send.ItemUploaded })
		up.job.UpdateItem(k, func(it *queue.Item) {
			it.Status = send.ItemDone
			it.Outcome = send.OutcomeCreated
		})
	}
}

// Both a failed post and a cancel end here, so no claimed row strands in
// 'sending', where retry and rescind cannot reach it.
func (up *contribUpload) failRemainder(i int, code, reason string) int {
	failed := 0
	for _, c := range up.chunks[i:] {
		for _, it := range c.items {
			if ferr := up.store.FailItem(it.ID, reason); ferr != nil {
				logx.Warnf("contrib: marking item %d failed: %v", it.ID, ferr)
			}
			failed++
		}
	}
	for k := up.spans[i][0]; k < up.total; k++ {
		up.job.UpdateItem(k, func(it *queue.Item) {
			it.Status = send.ItemFailed
			it.Outcome = send.OutcomeFailed
			it.ErrorCode = code
			it.Error = reason
		})
	}
	return failed
}

type contribUnit struct {
	kind   string
	tag    string
	tag2   string
	reason string
	hashes [][]byte
	items  []ptr.ContribItem
}

// Petitions go before pends and mapping rows group per tag, as the hydrus
// client uploads them.
func packContribChunks(items []ptr.ContribItem) []contribChunk {
	var petitions, pends []ptr.ContribItem
	for _, it := range items {
		switch it.Kind {
		case loader.ContribMappingPetition, loader.ContribSiblingPetition, loader.ContribParentPetition:
			petitions = append(petitions, it)
		default:
			pends = append(pends, it)
		}
	}

	var units []*contribUnit
	mappingUnits := map[string]*contribUnit{}
	addItem := func(it ptr.ContribItem) {
		switch it.Kind {
		case loader.ContribMappingAdd, loader.ContribMappingPetition:
			key := it.Kind + "\x00" + it.Tag + "\x00" + it.Reason
			u, ok := mappingUnits[key]
			if !ok {
				u = &contribUnit{kind: it.Kind, tag: it.Tag, reason: it.Reason}
				mappingUnits[key] = u
				units = append(units, u)
			}
			u.hashes = append(u.hashes, it.Hash)
			u.items = append(u.items, it)
		default:
			units = append(units, &contribUnit{
				kind: it.Kind, tag: it.Tag, tag2: it.Tag2, reason: it.Reason,
				items: []ptr.ContribItem{it},
			})
		}
	}
	for _, it := range petitions {
		addItem(it)
	}
	for _, it := range pends {
		addItem(it)
	}

	var chunks []contribChunk
	cur := contribChunk{update: &ptr.C2SUpdate{}}
	weight := 0
	cut := func() {
		if !cur.update.Empty() {
			chunks = append(chunks, cur)
		}
		cur = contribChunk{update: &ptr.C2SUpdate{}}
		weight = 0
	}
	emitMapping := func(u *contribUnit, hashes [][]byte, its []ptr.ContribItem) {
		action := ptr.ActionPend
		if u.kind == loader.ContribMappingPetition {
			action = ptr.ActionPetition
		}
		cur.update.AddMappings(action, u.tag, hashes, u.reason)
		cur.items = append(cur.items, its...)
		weight += len(hashes)
	}
	for _, u := range units {
		switch u.kind {
		case loader.ContribMappingAdd, loader.ContribMappingPetition:
			rest, restItems := u.hashes, u.items
			for len(rest) > 0 {
				if weight >= contribChunkWeight {
					cut()
				}
				room := contribChunkWeight - weight
				n := min(room, len(rest))
				emitMapping(u, rest[:n], restItems[:n])
				rest, restItems = rest[n:], restItems[n:]
			}
		default:
			if weight >= contribChunkWeight {
				cut()
			}
			action := ptr.ActionPend
			if u.kind == loader.ContribSiblingPetition || u.kind == loader.ContribParentPetition {
				action = ptr.ActionPetition
			}
			if u.kind == loader.ContribSibling || u.kind == loader.ContribSiblingPetition {
				cur.update.AddSibling(action, u.tag, u.tag2, u.reason)
			} else {
				cur.update.AddParent(action, u.tag, u.tag2, u.reason)
			}
			cur.items = append(cur.items, u.items...)
			weight++
		}
	}
	cut()
	return chunks
}

func (p *Processor) postContribChunk(ctx context.Context, sender ContribSender, chunk contribChunk) error {
	var err error
	for attempt := 0; attempt < contribPostRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt) * contribRetryBackoff):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		err = sender.PostUpdate(ctx, chunk.update)
		if err == nil {
			return nil
		}
		if !ptr.IsRetryable(err) {
			return err
		}
	}
	return err
}

func contribSummary(sent map[string]int, droppedKnown, droppedFiltered, failed int) string {
	line := fmt.Sprintf("committed %d tag adds, %d removal petitions, %d alias and %d implication suggestions",
		sent[loader.ContribMappingAdd],
		sent[loader.ContribMappingPetition]+sent[loader.ContribSiblingPetition]+sent[loader.ContribParentPetition],
		sent[loader.ContribSibling], sent[loader.ContribParent])
	if droppedKnown > 0 || droppedFiltered > 0 {
		line += fmt.Sprintf("; dropped %d (already on the PTR), %d (server tag filter)", droppedKnown, droppedFiltered)
	}
	if failed > 0 {
		line += fmt.Sprintf("; %d failed, kept for retry", failed)
	}
	return line
}
