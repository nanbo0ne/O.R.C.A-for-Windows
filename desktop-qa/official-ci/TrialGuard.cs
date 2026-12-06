using System;

// All limits are per fresh signed run, never inferred from an old receipt.
class TrialGuard {
    readonly object sync=new object();
    public long Generation,NotAfter,MaxMicros;
    public string Label;
    public decimal InputRate,CacheRate,OutputRate,Multiplier;
    public int MaxRequests,MaxOutput,Context;
    int requests;long reserved;
    public bool Reserve(long now,long generation,string label,int context){
        lock(sync){
            if(now>=NotAfter||Generation<=0||generation!=Generation||Label!=label||context!=Context||Context<=0||
               MaxRequests<1||MaxRequests>3||MaxOutput<1||MaxOutput>128||MaxMicros<1||MaxMicros>10000||
               InputRate<0||CacheRate<0||OutputRate<0||Multiplier<=0||requests>=MaxRequests)return false;
            long cost=(long)Math.Ceiling((Math.Max(InputRate,CacheRate)*Context+OutputRate*MaxOutput)*Multiplier);
            if(cost<=0||cost>MaxMicros-reserved)return false;
            requests++;reserved+=cost;return true;
        }
    }
    public static int SelfTest(){
        var g=new TrialGuard{Generation=902,NotAfter=200,Label="synthetic",Context=4096,MaxRequests=3,MaxOutput=128,MaxMicros=10000,InputRate=0.1m,CacheRate=0.01m,OutputRate=0.2m,Multiplier=1};
        if(g.Reserve(100,176,"synthetic",4096)||g.Reserve(200,902,"synthetic",4096)||g.Reserve(100,902,"other",4096))return 31;
        for(int i=0;i<3;i++)if(!g.Reserve(100,902,"synthetic",4096))return 32;
        if(g.Reserve(100,902,"synthetic",4096))return 33;
        var high=new TrialGuard{Generation=902,NotAfter=200,Label="synthetic",Context=4096,MaxRequests=3,MaxOutput=128,MaxMicros=10000,InputRate=10,OutputRate=1,Multiplier=1};
        if(high.Reserve(100,902,"synthetic",4096))return 34;
        return 0;
    }
}
