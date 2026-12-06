import copy
import json
import time
import unittest
from cryptography.hazmat.primitives.asymmetric import rsa
import broker_crypto as c

class BrokerCrypto(unittest.TestCase):
    @classmethod
    def setUpClass(cls):cls.key=rsa.generate_private_key(public_exponent=65537,key_size=3072)
    def context(self):
        return dict(repo='example/qa',run_id='123456',attempt='1',version='3.0.20',challenge='a'*64,stage='broker-request',expires=int(time.time())+90)
    def test_cipher_no_plain_body_or_credential(self):
        context=self.context();value={'body':'synthetic-raw-body','credential_sha256':'b'*64}
        e=c.encrypt(value,self.key.public_key(),context)
        self.assertNotIn('synthetic-raw-body',json.dumps(e))
        self.assertEqual(c.decrypt(e,self.key,{'run_id':'123456','stage':'broker-request'}),value)
    def test_wrong_run_wrong_attempt_and_tamper(self):
        e=c.encrypt({'synthetic':True},self.key.public_key(),self.context())
        for expected in ({'run_id':'different'},{'attempt':'2'},{'stage':'broker-result'}):
            with self.assertRaises(Exception):c.decrypt(e,self.key,expected)
        bad=copy.deepcopy(e);raw=bytearray(c.un64(bad['ciphertext']));raw[0]^=1;bad['ciphertext']=c.b64(raw)
        with self.assertRaises(Exception):c.decrypt(bad,self.key,{'run_id':'123456'})
    def test_wrong_key_and_expiry(self):
        context=self.context();context['expires']=int(time.time())-1
        e=c.encrypt({},self.key.public_key(),context)
        with self.assertRaises(Exception):c.decrypt(e,self.key,{'run_id':'123456'})
        e=c.encrypt({},self.key.public_key(),self.context())
        wrong=rsa.generate_private_key(public_exponent=65537,key_size=3072)
        with self.assertRaises(Exception):c.decrypt(e,wrong,{'run_id':'123456'})
    def test_signature_and_public_roundtrip(self):
        value={'kind':'broker-permit','encrypted':{'synthetic':True}}
        signed=c.sign(value,self.key)
        self.assertEqual(c.verify(signed,c.load_public(c.public(self.key))),value)
        signed['payload']=c.b64(c.dump({'kind':'go'}))
        with self.assertRaises(Exception):c.verify(signed,self.key.public_key())

if __name__=='__main__':unittest.main()
