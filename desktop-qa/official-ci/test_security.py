"""Offline fixtures only. No desktop, login, credentials, or network access."""
import base64
import copy
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from cryptography.hazmat.primitives import hashes,hmac,padding as sympad,serialization
from cryptography.hazmat.primitives.asymmetric import rsa,padding
from cryptography.hazmat.primitives.ciphers import Cipher,algorithms,modes
import bridge_crypto as host

ROOT=Path(__file__).resolve().parent

class Security(unittest.TestCase):
    @classmethod
    def setUpClass(cls):cls.key=rsa.generate_private_key(public_exponent=65537,key_size=3072)
    def envelope(self):
        context={'repo':'test/repo','run_id':'123456','attempt':'1','version':'3.0.20','stage':'challenge','expires':host.stamp()+120}
        value={'user_code':'ABCD-EFGH','verify_url':'https://login.aichat.diy/desktop?code=ABCD-EFGH','challenge':'a'*64,'context':context}
        material=b'x'*64;iv=b'i'*16
        pad=sympad.PKCS7(128).padder();raw=pad.update(host.dump(value))+pad.finalize()
        enc=Cipher(algorithms.AES(material[:32]),modes.CBC(iv)).encryptor();ct=enc.update(raw)+enc.finalize()
        envelope={'context':host.B64(host.dump(context)),'iv':host.B64(iv),'ciphertext':host.B64(ct),
            'wrapped':host.B64(self.key.public_key().encrypt(material,padding.OAEP(mgf=padding.MGF1(hashes.SHA256()),algorithm=hashes.SHA256(),label=None)))}
        mac=hmac.HMAC(material[32:],hashes.SHA256());mac.update('.'.join(envelope[k] for k in ('context','iv','ciphertext')).encode())
        envelope['mac']=host.B64(mac.finalize());return envelope
    def test_roundtrip(self):self.assertEqual(host.decrypt(self.envelope(),self.key,'test/repo','123456','1')['user_code'],'ABCD-EFGH')
    def test_wrong_run(self):
        with self.assertRaises(Exception):host.decrypt(self.envelope(),self.key,'test/repo','999999','1')
    def test_wrong_key(self):
        with self.assertRaises(Exception):host.decrypt(self.envelope(),rsa.generate_private_key(public_exponent=65537,key_size=3072),'test/repo','123456','1')
    def test_tamper(self):
        e=self.envelope();e['ciphertext']=host.B64(bytes([4])+host.UNB64(e['ciphertext'])[1:])
        with self.assertRaises(Exception):host.decrypt(e,self.key,'test/repo','123456','1')
    def test_ciphertext_has_no_code(self):self.assertNotIn('ABCD-EFGH',json.dumps(self.envelope()))
    def test_signature(self):
        e=host.sign(self.key,{'run_id':'123456','kind':'stop'})
        self.key.public_key().verify(host.UNB64(e['signature']),host.UNB64(e['payload']),padding.PSS(mgf=padding.MGF1(hashes.SHA256()),salt_length=32),hashes.SHA256())
    def test_identity_hash_is_attempt_scoped(self):
        import hashlib
        name='synthetic-test-account'
        self.assertNotEqual(hashlib.sha256(('a'*64+'\0'+name).encode()).hexdigest(),
                            hashlib.sha256(('b'*64+'\0'+name).encode()).hexdigest())
    def test_expired_envelope(self):
        e=self.envelope()
        context=json.loads(host.UNB64(e['context']));context['expires']=host.stamp()-1
        e['context']=host.B64(host.dump(context))
        with self.assertRaises(Exception):host.decrypt(e,self.key,'test/repo','123456','1')
    def test_no_export_wildcards(self):
        workflow=(ROOT.parents[1]/'.github/workflows/official-windows-ui-qa.yml').read_text()
        self.assertNotIn('path: ${{ runner.temp }}/orca-official-ci\n',workflow)
        self.assertNotIn('**',workflow)
        self.assertNotIn('secrets.',workflow)
    def test_no_model_in_preflight(self):
        code=(ROOT/'QaDriver.cs').read_text(encoding='utf-8')
        self.assertLess(code.index('if(S(C,"stage")=="preflight")'),code.index('Button("登录")'))
        self.assertIn('WaitControl("go",240)',code)
        self.assertIn('ask = [\\\"read_file\\\"]',code)
    def test_release_not_built(self):
        start=(ROOT/'start.ps1').read_text()
        self.assertNotIn('go build',start);self.assertNotIn('npm',start)
        self.assertIn('persist-credentials: false',(ROOT.parents[1]/'.github/workflows/official-windows-ui-qa.yml').read_text())
    def test_no_raw_output(self):
        code=(ROOT/'QaDriver.cs').read_text(encoding='utf-8')
        self.assertNotIn('Console.WriteLine',code)
        agent=code[code.index('static void Agent()'):code.index('static int Main')]
        self.assertNotIn('File.WriteAllText(Path.Combine(Pub',agent)
    def test_cross_runtime_crypto_when_compiled(self):
        exe=ROOT/'QaDriver.exe'
        if not exe.exists():self.skipTest('C# helper not compiled on this OS')
        with tempfile.TemporaryDirectory() as tmp:
            tmp=Path(tmp);p=self.key.public_key().public_numbers()
            public={k:host.B64(v.to_bytes((v.bit_length()+7)//8,'big')) for k,v in [('n',p.n),('e',p.e)]}
            (tmp/'public').write_text(host.B64(host.dump(public)))
            subprocess.run([str(exe),'--crypto-test',str(tmp/'public'),str(tmp/'cipher')],check=True,timeout=10)
            value=host.decrypt(json.loads((tmp/'cipher').read_bytes()),self.key,'test/repo','123456','1')
            self.assertEqual(value['challenge'],'a'*64)
            (tmp/'signed').write_bytes(host.dump(host.sign(self.key,{'kind':'stop','run_id':'123456'})))
            subprocess.run([str(exe),'--signature-test',str(tmp/'public'),str(tmp/'signed')],check=True,timeout=10)
    def test_compiled_url_and_proxy_policy(self):
        exe=ROOT/'QaDriver.exe'
        if not exe.exists():self.skipTest('C# helper not compiled on this OS')
        subprocess.run([str(exe),'--url-policy-test'],check=True,timeout=10)
        subprocess.run([str(exe),'--tool-observation-test'],check=True,timeout=10)
        subprocess.run([str(exe),'--trial-guard-test'],check=True,timeout=10)
        subprocess.run([str(exe),'--synthetic-exchange-test'],check=True,timeout=10)
        subprocess.run([str(exe),'--broker-gate-test'],check=True,timeout=30)
    def test_restart_preserves_profile(self):
        code=(ROOT/'QaDriver.cs').read_text(encoding='utf-8')
        self.assertIn('Launch(true)',code)
        self.assertIn('if(!preserveProfile)',code)
        self.assertIn('!e.Current.IsOffscreen',code[code.index('static bool ActiveToolApproval'):])
    def test_login_guard_and_private_certificate(self):
        code=(ROOT/'OwnedBrowser.cs').read_text()
        self.assertIn('method=="GET"&&target=="/v1/models"',code)
        self.assertIn('q.AllowAutoRedirect=false',code)
        self.assertIn('!headers.ContainsKey("Transfer-Encoding")',code)
        self.assertNotIn('ServerCertificateValidationCallback',code)
        start=(ROOT/'start.ps1').read_text()
        self.assertIn("if($context.stage -in @('login','agent','contract','legacy-contract','broker','broker-contract'))",start)
        self.assertIn('AddHours(1)',start)
        self.assertIn('catalog-cert-thumbprint.txt',(ROOT/'cleanup.ps1').read_text())
    def test_real_forwarding_blocked_until_exact_transport(self):
        code=(ROOT/'OwnedBrowser.cs').read_text()
        self.assertIn('throw new InvalidOperationException("EXACT_LOCAL_QUOTE_TRANSPORT_NOT_ATTACHED")',code)
        self.assertLess(code.index('EXACT_LOCAL_QUOTE_TRANSPORT_NOT_ATTACHED'),code.index('Guard.Reserve'))
    def test_user_marker_and_tool_return_are_not_auxiliary(self):
        code=(ROOT/'SyntheticExchange.cs').read_text(encoding='utf-8')
        self.assertIn('Get(m,"role")=="user"&&Get(m,"content")==Prompt',code)
        self.assertIn('Get(returned[0],"tool_call_id")!=CallId',code)
        self.assertIn('ACTUAL_FILE_CONTENT_MISSING',code)
        self.assertIn('Bodies.Count>=2',code)

if __name__=='__main__':unittest.main()
