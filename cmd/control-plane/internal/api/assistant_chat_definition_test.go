// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// Definition questions (assistant_chat_definition.go): a question about what a concept is goes to the plain answer; a question with a measure, a time or a value of its own stays a data question.
func TestIsDefinitionQuestionTable(t *testing.T) {
	yes := []string{
		// English
		"What is a failed login?", "what is a privileged user", "What are privileged users?", "What is the difference between DDL and DML?", "difference between a role and a user",
		"What does a dormant account mean?", "what does DROP TABLE mean", "Explain what a privileged user is", "explain failed logins", "Define service account", "meaning of off-hours access",
		"What's a policy violation?",
		// Turkish
		"Başarısız giriş nedir?", "Ayrıcalıklı kullanıcı ne demek?", "Uykudaki hesap ne anlama gelir?", "Servis hesabı nedir", "Ayrıcalıklı kullanıcıyı açıkla", "DDL ile DML arasındaki fark nedir?",
		"rol ile kullanıcı arasındaki fark",
	}
	for _, q := range yes {
		if !isDefinitionQuestion(q) {
			t.Errorf("%q is a definition question", q)
		}
	}
	no := []string{
		// a measure, a time, a value, a list: data questions
		"What is the number of failed logins today?", "what are the top users", "What is the most used table?", "What are the failed logins of user ATA?", "what is the last login of QS141T",
		"What is the count of DROP statements yesterday", "Which users had failed logins?", "How many failed logins were there?", "Show the failed logins", "Explain the failed logins of yesterday",
		"What happened on 2026-12-16?", "what is 192.0.2.5 doing", "who ran DROP TABLE",
		"Bugün başarısız giriş sayısı nedir?", "En çok giriş yapan kullanıcı nedir?", "Dün kaç başarısız giriş oldu?", "Başarısız girişleri göster", "ATA kullanıcısının son girişi nedir", "geçen hafta DROP komutu nedir",
		// a follow-up is never a definition (the follow-up rule runs first)
		"and what is a failed login?", "peki başarısız giriş nedir?",
		// not a question about a concept
		"failed logins last week", "", "hello",
	}
	for _, q := range no {
		if isDefinitionQuestion(q) {
			t.Errorf("%q is NOT a definition question", q)
		}
	}
}
