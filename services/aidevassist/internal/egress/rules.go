package egress

import "github.com/betterleaks/betterleaks/v2/config"

// ownRules are rules of gitleaks 8.30.1 (config/gitleaks.toml of https://github.com/gitleaks/gitleaks,
// MIT licence, Copyright (c) 2019 Zachary Rice) that the library does not have, that report there only
// together with another value or word, or that know fewer formats there. The expression, the
// description and the keywords are unchanged; the entropy became a filter. The prefix of the ids
// keeps them apart from the ids of the library.
func ownRules() []config.Rule {
	return []config.Rule{
		// Missing in the library.
		{
			ID:          "gitleaks-adobe-client-id",
			Description: "Detected a pattern that resembles an Adobe OAuth Web Client ID, posing a risk of compromised Adobe integrations and data breaches.",
			Regex:       `(?i)[\w.-]{0,50}?(?:adobe)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-f0-9]{32})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"adobe"},
			FilterExpr:  entropyUpTo("2"),
		},
		{
			ID:          "gitleaks-bittrex-secret-key",
			Description: "Detected a Bittrex Secret Key, potentially compromising cryptocurrency transactions and financial security.",
			Regex:       `(?i)[\w.-]{0,50}?(?:bittrex)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{32})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"bittrex"},
		},
		{
			ID:          "gitleaks-cloudflare-api-key",
			Description: "Detected a Cloudflare API Key, potentially compromising cloud application deployments and operational security.",
			Regex:       `(?i)[\w.-]{0,50}?(?:cloudflare)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9_-]{40})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"cloudflare"},
			FilterExpr:  entropyUpTo("2"),
		},
		{
			ID:          "gitleaks-datadog-access-token",
			Description: "Detected a Datadog Access Token, potentially risking monitoring and analytics data exposure and manipulation.",
			Regex:       `(?i)[\w.-]{0,50}?(?:datadog)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{40})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"datadog"},
		},
		{
			ID:          "gitleaks-etsy-access-token",
			Description: "Found an Etsy Access Token, potentially compromising Etsy shop management and customer data.",
			Regex:       `(?i)[\w.-]{0,50}?(?:(?-i:ETSY|[Ee]tsy))(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{24})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"etsy"},
			FilterExpr:  entropyUpTo("3"),
		},
		{
			ID:          "gitleaks-flutterwave-public-key",
			Description: "Detected a Finicity Public Key, potentially exposing public cryptographic operations and integrations.",
			Regex:       `FLWPUBK_TEST-(?i)[a-h0-9]{32}-X`,
			Keywords:    []string{"flwpubk_test"},
			FilterExpr:  entropyUpTo("2"),
		},
		{
			ID:          "gitleaks-jfrog-api-key",
			Description: "Found a JFrog API Key, posing a risk of unauthorized access to software artifact repositories and build pipelines.",
			Regex:       `(?i)[\w.-]{0,50}?(?:jfrog|artifactory|bintray|xray)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{73})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"jfrog", "artifactory", "bintray", "xray"},
		},
		{
			ID:          "gitleaks-jfrog-identity-token",
			Description: "Discovered a JFrog Identity Token, potentially compromising access to JFrog services and sensitive software artifacts.",
			Regex:       `(?i)[\w.-]{0,50}?(?:jfrog|artifactory|bintray|xray)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{64})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"jfrog", "artifactory", "bintray", "xray"},
		},
		{
			ID:          "gitleaks-lob-pub-api-key",
			Description: "Detected a Lob Publishable API Key, posing a risk of exposing mail and print service integrations.",
			Regex:       `(?i)[\w.-]{0,50}?(?:lob)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}((test|live)_pub_[a-f0-9]{31})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"test_pub", "live_pub", "_pub"},
		},

		// Reported in the library only together with another value or word.
		{
			ID:          "gitleaks-alibaba-access-key-id",
			Description: "Detected an Alibaba Cloud AccessKey ID, posing a risk of unauthorized cloud resource access and potential data compromise.",
			Regex:       `\b(LTAI(?i)[a-z0-9]{20})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"ltai"},
			FilterExpr:  entropyUpTo("2"),
		},
		{
			ID:          "gitleaks-algolia-api-key",
			Description: "Identified an Algolia API Key, which could result in unauthorized search operations and data exposure on Algolia-managed platforms.",
			Regex:       `(?i)[\w.-]{0,50}?(?:algolia)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{32})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"algolia"},
		},
		{
			ID:          "gitleaks-alibaba-secret-key",
			Description: "Discovered a potential Alibaba Cloud Secret Key, potentially allowing unauthorized operations and data access within Alibaba Cloud.",
			Regex:       `(?i)[\w.-]{0,50}?(?:alibaba)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{30})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"alibaba"},
			FilterExpr:  entropyUpTo("2"),
		},
		{
			ID:          "gitleaks-artifactory-api-key",
			Description: "Detected an Artifactory api key, posing a risk unauthorized access to the central repository.",
			Regex:       `\bAKCp[A-Za-z0-9]{69}\b`,
			Keywords:    []string{"akcp"},
			FilterExpr:  entropyUpTo("4.5"),
		},
		{
			ID:          "gitleaks-artifactory-reference-token",
			Description: "Detected an Artifactory reference token, posing a risk of impersonation and unauthorized access to the central repository.",
			Regex:       `\bcmVmd[A-Za-z0-9]{59}\b`,
			Keywords:    []string{"cmvmd"},
			FilterExpr:  entropyUpTo("4.5"),
		},
		{
			ID:          "gitleaks-azure-ad-client-secret",
			Description: "Azure AD Client Secret",
			Regex:       `(?:^|[\\'"\x60\s>=:(,)])([a-zA-Z0-9_~.]{3}\dQ~[a-zA-Z0-9_~.-]{31,34})(?:$|[\\'"\x60\s<),])`,
			Keywords:    []string{"q~"},
			FilterExpr:  entropyUpTo("3"),
		},
		{
			ID:          "gitleaks-clickhouse-cloud-api-secret-key",
			Description: "Identified a pattern that may indicate clickhouse cloud API secret key, risking unauthorized clickhouse cloud api access and data breaches on ClickHouse Cloud platforms.",
			Regex:       `\b(4b1d[A-Za-z0-9]{38})\b`,
			Keywords:    []string{"4b1d"},
			FilterExpr:  entropyUpTo("3"),
		},
		{
			ID:          "gitleaks-planetscale-api-token",
			Description: "Identified a PlanetScale API token, potentially compromising database management and operations.",
			Regex:       `\b(pscale_tkn_(?i)[\w=\.-]{32,64})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"pscale_tkn_"},
			FilterExpr:  entropyUpTo("3"),
		},
		{
			ID:          "gitleaks-twilio-api-key",
			Description: "Found a Twilio API Key, posing a risk to communication services and sensitive customer interaction data.",
			Regex:       `SK[0-9a-fA-F]{32}`,
			Keywords:    []string{"sk"},
			FilterExpr:  entropyUpTo("3"),
		},
		{
			ID:          "gitleaks-vault-service-token",
			Description: "Identified a Vault Service Token, potentially compromising infrastructure security and access to sensitive credentials.",
			Regex:       `\b((?:hvs\.[\w-]{90,120}|s\.(?i:[a-z0-9]{24})))(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"hvs.", "s."},
			// The allowlist of the rule: a token of letters only is a name in code.
			FilterExpr: entropyUpTo("3.5") + ` || matchesAny(finding["secret"], ["s\\.[A-Za-z]{24}"])`,
		},

		// Known to the library with fewer formats.
		{
			ID:          "gitleaks-atlassian-api-token",
			Description: "Detected an Atlassian API token, posing a threat to project management and collaboration tool security and data confidentiality.",
			Regex:       `(?i)[\w.-]{0,50}?(?:(?-i:ATLASSIAN|[Aa]tlassian)|(?-i:CONFLUENCE|[Cc]onfluence)|(?-i:JIRA|[Jj]ira))(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{20}[a-f0-9]{4})(?:[\x60'"\s;]|\\[nr]|$)|\b(ATATT3[A-Za-z0-9_\-=]{186})(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"atlassian", "confluence", "jira", "atatt3"},
			FilterExpr:  entropyUpTo("3.5"),
		},
		{
			ID:          "gitleaks-flyio-access-token",
			Description: "Uncovered a Fly.io API key",
			Regex:       `\b((?:fo1_[\w-]{43}|fm1[ar]_[a-zA-Z0-9+\/]{100,}={0,3}|fm2_[a-zA-Z0-9+\/]{100,}={0,3}))(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"fo1_", "fm1", "fm2_"},
			FilterExpr:  entropyUpTo("4"),
		},
		{
			ID:          "gitleaks-sourcegraph-access-token",
			Description: "Sourcegraph is a code search and navigation engine.",
			Regex:       `(?i)\b(\b(sgp_(?:[a-fA-F0-9]{16}|local)_[a-fA-F0-9]{40}|sgp_[a-fA-F0-9]{40}|[a-fA-F0-9]{40})\b)(?:[\x60'"\s;]|\\[nr]|$)`,
			Keywords:    []string{"sgp_", "sourcegraph"},
			FilterExpr:  entropyUpTo("3"),
		},
	}
}

// entropyUpTo drops a finding whose entropy is at most limit, as gitleaks does. The filter of a rule
// says what to skip.
func entropyUpTo(limit string) string { return `entropy(finding["secret"]) <= ` + limit }
