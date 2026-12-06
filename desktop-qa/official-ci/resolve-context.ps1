function Resolve-QaContext {
 param([System.Collections.IDictionary]$Values)
 function Value([string]$name,[string]$fallback='') {
  $v=[string]$Values[$name];if([string]::IsNullOrWhiteSpace($v)){return $fallback};return $v
 }
 $event=Value 'QA_EVENT_NAME' (Value 'GITHUB_EVENT_NAME')
 $ref=Value 'QA_REF' (Value 'GITHUB_REF')
 $version=Value 'QA_VERSION' '3.0.20'
 $stage=Value 'QA_STAGE' 'preflight'
 $key=Value 'QA_PUBLIC_KEY'
 if($event -eq 'push'){
  if($ref -ne 'refs/heads/codex/official-windows-ui-qa'){throw 'PUSH_REF_REFUSED'}
  $version='3.0.20';$stage='preflight';$key=''
 }elseif($event -ne 'workflow_dispatch'){throw 'EVENT_REFUSED'}
 if($stage -notin @('preflight','browser','login','agent','contract','legacy-contract','broker','broker-contract')){throw 'STAGE_REFUSED'}
 if($stage -eq 'legacy-contract' -and $version -ne '3.0.19'){throw 'LEGACY_VERSION_REQUIRED'}
 if($version -notin @('3.0.19','3.0.20')){throw 'VERSION_REFUSED'}
 $run=Value 'QA_RUN_ID' (Value 'GITHUB_RUN_ID')
 $attempt=Value 'QA_ATTEMPT' (Value 'GITHUB_RUN_ATTEMPT')
 $repo=Value 'QA_REPOSITORY' (Value 'GITHUB_REPOSITORY')
 if($run -notmatch '^[0-9]{5,20}$' -or $attempt -notmatch '^[1-9][0-9]*$'){throw 'RUN_IDENTITY_REFUSED'}
 if($repo -notmatch '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'){throw 'REPOSITORY_REFUSED'}
 if($stage -notin @('preflight','contract','legacy-contract') -and !$key){throw 'PUBLIC_KEY_REQUIRED'}
 if($stage -eq 'preflight'){$key=''}
 return @{event=$event;version=$version;stage=$stage;publicKey=$key;runId=$run;attempt=$attempt;repository=$repo}
}
