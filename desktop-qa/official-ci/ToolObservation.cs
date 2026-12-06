// Only actionable visible approvals count, not hidden accessibility history.
class ToolObservation {
    public enum State { WaitingForDismissal, WaitingForResult, RepeatedApproval, Complete }
    bool dismissed;
    public State Observe(bool visibleApproval,bool exactProduct,bool toolReceipt,bool idle){
        if(!dismissed){
            if(visibleApproval)return State.WaitingForDismissal;
            dismissed=true;
        }
        if(visibleApproval)return State.RepeatedApproval;
        return exactProduct&&toolReceipt&&idle ? State.Complete : State.WaitingForResult;
    }
    public static int SelfTest(){
        var s=new ToolObservation();
        if(s.Observe(true,false,false,false)!=State.WaitingForDismissal)return 21;
        if(s.Observe(false,false,false,false)!=State.WaitingForResult)return 22;
        if(s.Observe(false,true,false,true)!=State.WaitingForResult)return 23;
        if(s.Observe(false,true,true,true)!=State.Complete)return 24;
        if(s.Observe(true,true,true,true)!=State.RepeatedApproval)return 25;
        return 0;
    }
}
