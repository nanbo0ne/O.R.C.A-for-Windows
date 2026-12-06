#requires -Version 7.0
$ErrorActionPreference='Stop'
. "$PSScriptRoot/resolve-context.ps1"
function Require($ok,$message){if(!$ok){throw $message}}
$base=@{GITHUB_EVENT_NAME='push';GITHUB_REF='refs/heads/codex/official-windows-ui-qa';GITHUB_RUN_ID='123456789';GITHUB_RUN_ATTEMPT='2';GITHUB_REPOSITORY='example/project'}
$r=Resolve-QaContext $base
Require ($r.stage -eq 'preflight' -and $r.version -eq '3.0.20' -and $r.runId -eq '123456789' -and $r.attempt -eq '2') 'Push fallback failed'
$base.QA_STAGE='agent';$base.QA_VERSION='3.0.19';$base.QA_PUBLIC_KEY='must-be-discarded'
$r=Resolve-QaContext $base
Require ($r.stage -eq 'preflight' -and $r.version -eq '3.0.20' -and !$r.publicKey) 'Push escalation allowed'
$base.GITHUB_REF='refs/heads/main'
$refused=$false;try{Resolve-QaContext $base|Out-Null}catch{$refused=$true}
Require $refused 'Other push branch allowed'
$base.GITHUB_EVENT_NAME='workflow_dispatch';$base.QA_STAGE='preflight';$base.QA_VERSION='3.0.19'
$r=Resolve-QaContext $base
Require ($r.version -eq '3.0.19' -and $r.stage -eq 'preflight' -and !$r.publicKey) 'Dispatch preflight wrong'
$base.QA_STAGE='agent';$base.QA_PUBLIC_KEY='public-key'
$r=Resolve-QaContext $base
Require ($r.stage -eq 'agent' -and $r.publicKey -eq 'public-key') 'Explicit dispatch lost'
$base.Remove('GITHUB_RUN_ID')
$refused=$false;try{Resolve-QaContext $base|Out-Null}catch{$refused=$true}
Require $refused 'Missing run ID accepted'
$base.QA_RUN_ID='123456789';$base.QA_ATTEMPT='1';$base.QA_REPOSITORY='example/project'
$r=Resolve-QaContext $base
Require ($r.runId -eq '123456789') 'QA run ID missing'
Write-Output 'Context tests passed: push forced preflight, branch refusal, dispatch and ID fallback.'
