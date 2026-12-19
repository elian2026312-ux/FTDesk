// SPDX-License-Identifier: MIT
pragma solidity 0.8.30;
interface IFt {
    function approve(address,uint256) external returns(bool);
    function transferFrom(address,address,uint256) external returns(bool);
    function allowance(address,address) external view returns(uint256);
    function balanceOf(address) external view returns(uint256);
}
interface IGame {
    function entryFee() external view returns(uint256);
    function joinGame() external;
    function currentGameId() external view returns(uint64);
    function getWaitingCount() external view returns(uint256);
    function waitingQueue(uint256) external view returns(address);
}
interface ISeat { function enterOne() external returns(bytes4); }
// One narrow permission: use up to 90 FT per entry at the fixed FT arena.
// Only the immutable owner can fund a 24-seat entry. No generic execution or withdrawals.
contract FTTeam {
    address public immutable owner;
    address public immutable implementation;
    address constant ARENA = address(bytes20(hex"ff39bf97df2c382c967adb80356d516247441111"));
    address constant FT = address(bytes20(hex"fff115a7a3c811108ec4e1a7d2272a5e862e1111"));
    mapping(address=>bool) public member;
    constructor(){require(block.chainid==6714);owner=msg.sender;implementation=address(this);}
    modifier onlyOwner(){require(address(this)==implementation && msg.sender==owner && block.chainid==6714);_;}
    function setMembers(address[] calldata seats,bool status) external onlyOwner {
        require(seats.length>0 && seats.length<=100);
        for(uint256 i=0;i<seats.length;i++){
            address who=seats[i];require(who!=address(0) && who!=owner && who!=implementation);
            member[who]=status;
        }
    }
    // Queue must be empty in the transaction itself, not just at the time of the RPC call.
    function join24(address[] calldata seats,uint256 previous,uint256 exact,uint256 deadline) external onlyOwner {
        require(seats.length==24 && exact<=2160 ether);
        require(block.timestamp<=deadline && deadline/1 days==block.timestamp/1 days);
        IGame arena=IGame(ARENA);
        require(arena.getWaitingCount()==0 && arena.currentGameId()==previous && arena.entryFee()==90 ether);
        IFt coin=IFt(FT);
        require(coin.allowance(owner,implementation)==exact);
        bytes32 mark=keccak256(abi.encodePacked(hex"ef0100",implementation));
        uint256 left=exact;
        for(uint256 i=0;i<24;++i){
            address who=seats[i];
            require(member[who] && who.codehash==mark);
            for(uint256 j=0;j<i;++j) require(seats[j]!=who);
            uint256 b=coin.balanceOf(who);
            if(b<90 ether){
                uint256 need=90 ether-b;
                left-=need;
                require(coin.transferFrom(owner,who,need));
                require(coin.balanceOf(who)==90 ether);
            }
            require(ISeat(who).enterOne()==ISeat.enterOne.selector);
            if(i<23) require(arena.getWaitingCount()==i+1 && arena.waitingQueue(i)==who);
        }
        require(left==0 && coin.allowance(owner,implementation)==0);
        require(arena.currentGameId()==previous+1 && arena.getWaitingCount()==0);
    }
    function enterOne() external returns(bytes4){
        require(block.chainid==6714 && address(this)!=implementation && msg.sender==implementation);
        require(FTTeam(implementation).member(address(this)));
        require(IGame(ARENA).entryFee()==90 ether);
        IFt coin=IFt(FT);
        uint256 allowed=coin.allowance(address(this),ARENA);
        if(allowed!=90 ether){
            if(allowed>0) require(coin.approve(ARENA,0));
            require(coin.approve(ARENA,90 ether));
        }
        IGame(ARENA).joinGame();
        if(coin.allowance(address(this),ARENA)>0) require(coin.approve(ARENA,0));
        return ISeat.enterOne.selector;
    }
}