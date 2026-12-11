package store_test

import "github.com/nodeloc/goepay/internal/model"

func init() {
	tableModels["ledger_accounts"] = model.LedgerAccount{}
	tableModels["journal_entries"] = model.JournalEntry{}
	tableModels["journal_lines"] = model.JournalLine{}
	tableModels["ledger_daily"] = model.LedgerDaily{}
	tableModels["ledger_rollups"] = model.LedgerRollup{}
	tableModels["ledger_checks"] = model.LedgerCheck{}
}
